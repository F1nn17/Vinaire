package stream

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"k8s.io/client-go/tools/cache"
)

// A cache whose informer can't list or watch keeps its old objects: it must not pass for the current state.
func TestPodCacheIsNotUsableWhileItsInformerFails(t *testing.T) {
	now := time.Now()
	synced := false
	p := &informerCache{indexer: cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{}), synced: func() bool { return synced }, now: func() time.Time { return now }}
	want := func(usable bool, when string) {
		t.Helper()
		if p.Usable() != usable {
			t.Errorf("%s: usable = %v", when, !usable)
		}
		if _, ok := p.Pods(""); ok != usable {
			t.Errorf("%s: Pods ok = %v", when, ok)
		}
	}
	p.ok()
	want(false, "not synced")
	synced = true
	want(true, "synced")
	p.failed()
	want(false, "a call failed")
	now = now.Add(time.Hour)
	want(false, "failed and nothing succeeded since")
	p.failed()
	p.ok()
	want(false, "just recovered")
	now = now.Add(podCacheSettle - time.Second)
	want(false, "still settling")
	now = now.Add(time.Second)
	want(true, "settled")

	r := &cache.Reflector{}
	p.onWatchError(context.Background(), r, io.EOF)
	want(true, "a watch ended normally")
	p.onWatchError(context.Background(), r, errors.New("too old resource version"))
	want(false, "an error inside the watch")
}
