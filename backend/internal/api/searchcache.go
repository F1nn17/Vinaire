package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/metadata"
	"k8s.io/client-go/rest"

	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/safego"
)

// The search box asks for the names of ten kinds, and listing them was the slowest path under load (Roadmap
// Phase 140). Two things make it cheaper, neither of which widens what a person sees:
//
//   - only object metadata is asked for (PartialObjectMetadata), so neither the API server nor Vinaire encodes
//     specs, statuses or Secret data just to read a name;
//   - the names are kept for a few seconds, per identity: the key is a hash of the very credential the list was
//     made with, plus the registry entry it was made against. One person's names are never served to another,
//     and nothing is ever filled with Vinaire's own identity. A right that is taken away stops showing within
//     searchCacheTTL, the same bound the live-update stream has (authzCacheTTL). Errors (a 403 among them) are
//     not kept.

const (
	searchCacheTTL = 10 * time.Second
	// searchCacheMaxNames bounds the memory the cache may hold, over all identities together.
	searchCacheMaxNames = 500_000
	// searchFillConcurrency bounds how many lists search has in flight at once, over all people.
	searchFillConcurrency = 16
	// searchFillPerPerson is how many of them one person can hold, so that the others aren't kept waiting by them.
	searchFillPerPerson = 4
	searchFillTimeout   = 30 * time.Second
)

type objectName struct{ namespace, name string }

type searchEntry struct {
	names   []objectName
	expires time.Time
}

type searchCache struct {
	mu      sync.Mutex
	entries map[string]searchEntry
	size    int
	group   singleflight.Group
	slots   chan struct{}
	people  map[string]*personSlots
	waited  func(limit string, d time.Duration) // limit is "person" or "total"; may be nil
	now     func() time.Time                    // tests
}

func (c *searchCache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// personSlots are one person's share of the slots; users counts who holds or awaits one, so the entry can go.
type personSlots struct {
	slots chan struct{}
	users int
}

// acquire takes one of the person's slots, then one of everybody's. In that order: someone waiting for their own
// share holds nothing others could use.
func (c *searchCache) acquire(ctx context.Context, who string) (func(), error) {
	c.mu.Lock()
	if c.slots == nil {
		c.slots, c.people = make(chan struct{}, searchFillConcurrency), map[string]*personSlots{}
	}
	all, p := c.slots, c.people[who]
	if p == nil {
		p = &personSlots{slots: make(chan struct{}, searchFillPerPerson)}
		c.people[who] = p
	}
	p.users++
	c.mu.Unlock()

	leave := func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if p.users--; p.users == 0 {
			delete(c.people, who)
		}
	}
	take := func(slots chan struct{}, limit string) error {
		start := time.Now()
		if c.waited != nil {
			defer func() { c.waited(limit, time.Since(start)) }()
		}
		select {
		case slots <- struct{}{}:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err := take(p.slots, "person"); err != nil {
		leave()
		return nil, err
	}
	if err := take(all, "total"); err != nil {
		<-p.slots
		leave()
		return nil, err
	}
	return func() { <-all; <-p.slots; leave() }, nil
}

// searchKey names one person's view of one kind in one cluster. The credential is hashed: the map never holds it.
func searchKey(entry *clusters.Entry, cfg *rest.Config, gvr schema.GroupVersionResource) string {
	h := sha256.New()
	for _, part := range [][]byte{[]byte(cfg.BearerToken), []byte(cfg.BearerTokenFile), []byte(cfg.Username), cfg.CertData} {
		fmt.Fprintf(h, "%d:", len(part))
		h.Write(part)
	}
	// the entry's address: replaced credentials or a removed and re-added cluster make a new one
	return fmt.Sprintf("%s|%p|%s|%s", hex.EncodeToString(h.Sum(nil)), entry, entry.Name, gvr.String())
}

// names lists gvr's object names as cfg's identity, from the cache when that identity asked a moment ago.
// Simultaneous requests of one identity share one list. who is the person, for their share of the slots.
func (c *searchCache) names(ctx context.Context, who string, entry *clusters.Entry, cfg *rest.Config, gvr schema.GroupVersionResource) ([]objectName, error) {
	key := searchKey(entry, cfg, gvr)
	c.mu.Lock()
	if e, ok := c.entries[key]; ok && c.clock().Before(e.expires) {
		c.mu.Unlock()
		return e.names, nil
	}
	c.mu.Unlock()

	done := c.group.DoChan(key, func() (_ any, err error) {
		// singleflight raises a panic of this function again where nothing can recover it; as an error, everyone
		// waiting gets it and nothing is cached
		defer func() {
			if v := recover(); v != nil {
				err = safego.Report(safego.SearchList, v)
			}
		}()
		// shared by everyone waiting for it, so one of them leaving must not cancel it
		fill, cancel := context.WithTimeout(context.WithoutCancel(ctx), searchFillTimeout)
		defer cancel()
		release, err := c.acquire(fill, who)
		if err != nil {
			return nil, err
		}
		defer release()
		asked := c.clock() // the age of an answer counts from the question
		client, err := metadata.NewForConfig(cfg)
		if err != nil {
			return nil, err
		}
		list, err := client.Resource(gvr).List(fill, metav1.ListOptions{})
		if err != nil {
			return nil, err
		}
		names := make([]objectName, len(list.Items))
		for i, o := range list.Items {
			names[i] = objectName{o.Namespace, o.Name}
		}
		c.put(key, searchEntry{names: names, expires: asked.Add(searchCacheTTL)})
		return names, nil
	})
	select {
	case r := <-done:
		if r.Err != nil {
			return nil, r.Err
		}
		return r.Val.([]objectName), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// put stores an answer, dropping expired ones and, past the size bound, others until it fits.
func (c *searchCache) put(key string, e searchEntry) {
	// an empty answer still costs its key
	cost := func(e searchEntry) int { return len(e.names) + 1 }
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]searchEntry{}
	}
	now := c.clock()
	for k, old := range c.entries {
		if k == key || !now.Before(old.expires) {
			c.size -= cost(old)
			delete(c.entries, k)
		}
	}
	for k, old := range c.entries {
		if c.size+cost(e) <= searchCacheMaxNames {
			break
		}
		c.size -= cost(old)
		delete(c.entries, k)
	}
	if cost(e) > searchCacheMaxNames {
		return
	}
	c.entries[key] = e
	c.size += cost(e)
}
