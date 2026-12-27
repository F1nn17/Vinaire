package gitops

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"k8s.io/client-go/rest"

	"github.com/f1nn17/vinaire/backend/internal/clusters"
)

// Errors the HTTP layer turns into statuses.
var (
	ErrUnavailable = errors.New("GitOps isn't available: there is nowhere to keep its configuration (Vinaire isn't running in a cluster and VINAIRE_DATA_DIR isn't set)")
	ErrUnencrypted = errors.New("refusing to store credentials: the configuration store isn't encrypted (give Vinaire access to its key Secret or set CLUSTER_STORE_KEY)")
	ErrNotFound    = errors.New("not found")
	ErrInvalid     = errors.New("invalid request")
	ErrConflict    = errors.New("conflict")
)

const (
	docName           = "gitops"
	defaultInterval   = 180
	minInterval       = 30
	maxInterval       = 3600
	maxSourcesCluster = 20
	maxSourcesTotal   = 100
	maxParallel       = 3
	reconcileTimeout  = 5 * time.Minute
	checkTimeout      = 25 * time.Second
	maxAuditedObjects = 50
	maxStatusObjects  = maxObjects
	identifyTimeout   = 15 * time.Second
)

// ClusterLookup is the part of the cluster registry the manager needs.
type ClusterLookup interface {
	Get(name string) (*clusters.Entry, bool)
}

// AuditFunc records an action that has no HTTP request behind it (a background
// sync). detail never contains credentials.
type AuditFunc func(action, name, identity string, detail map[string]any)

// Manager owns the per-cluster modes and the native sources, and runs one worker
// per source of a cluster whose mode is "native".
type Manager struct {
	store    clusters.DocStore // nil: GitOps unavailable
	registry ClusterLookup
	fetcher  Fetcher
	audit    AuditFunc
	leader   func() bool // nil = this replica always polls

	// replaceable in tests
	newApplier func(cfg *rest.Config, src Source) (Applier, error)
	identify   func(ctx context.Context, entry *clusters.Entry, token string) (identity string, clusterAdmin bool, err error)
	now        func() time.Time

	sem chan struct{}

	mu    sync.Mutex
	root  context.Context
	modes map[string]Mode
	srcs  map[string]*runtime

	lastHash [32]byte // of the stored document this replica last applied (Sync)
	haveHash bool
	// gen is bumped by every applyLocked (every local change of the configuration); see Sync.
	gen atomic.Uint64

	// the status document shared between replicas, as last read (shared.go)
	sharedMu  sync.Mutex
	shared    sharedDoc
	sharedErr error
	sharedAt  time.Time
}

type runtime struct {
	src     Source
	cancel  context.CancelFunc
	trigger chan Caller // a manual sync, carrying who asked

	mu       sync.Mutex
	status   Status
	lastKeys map[string]ObjectRef
	warnings []string
	heldSeen string // what was last put on record as waiting for a person
	manual   bool   // the sync in progress, or the last one, was a "Sync now"
	// sharedUpTo is the CheckedAt of the newest result of this replica that the shared document already covers
	sharedUpTo time.Time
}

// NewManager builds a manager. store may be nil, in which case every write
// reports ErrUnavailable and reads show everything off.
func NewManager(store clusters.DocStore, registry ClusterLookup, fetcher Fetcher, audit AuditFunc) *Manager {
	return &Manager{
		store: store, registry: registry, fetcher: fetcher, audit: audit,
		newApplier: NewApplier, identify: whoAmI, now: time.Now,
		sem:   make(chan struct{}, maxParallel),
		modes: map[string]Mode{}, srcs: map[string]*runtime{},
	}
}

// Available reports whether configuration can be kept.
func (m *Manager) Available() bool { return m.store != nil }

// Start loads the saved configuration and starts the workers. ctx ends them all.
func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.root = ctx
	if m.store == nil {
		return nil
	}
	data, err := m.store.LoadDoc(ctx, docName)
	if err != nil {
		return fmt.Errorf("loading the GitOps configuration: %w", err)
	}
	cfg, err := parseConfig(data)
	if err != nil {
		return fmt.Errorf("parsing the GitOps configuration: %w", err)
	}
	m.applyLocked(cfg, data)
	return nil
}

// Mode returns the cluster's GitOps mode (off if never set).
func (m *Manager) Mode(cluster string) Mode {
	m.mu.Lock()
	defer m.mu.Unlock()
	if mode, ok := m.modes[cluster]; ok {
		return mode
	}
	return ModeOff
}

// SetMode changes a cluster's mode. Leaving "native" stops its workers (the
// sources stay configured, and run again if native is chosen again).
func (m *Manager) SetMode(ctx context.Context, cluster string, mode Mode) error {
	if _, ok := ParseMode(string(mode)); !ok {
		return fmt.Errorf("%w: mode must be off, native or argocd", ErrInvalid)
	}
	if _, ok := m.registry.Get(cluster); !ok {
		return fmt.Errorf("cluster %q: %w", cluster, ErrNotFound)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.store == nil {
		return ErrUnavailable
	}
	cfg, raw, err := m.mutateLocked(ctx, func(cfg *storedConfig) (bool, error) {
		if cur, ok := cfg.Modes[cluster]; ok && cur == mode {
			return false, nil
		}
		cfg.Modes[cluster] = mode
		return true, nil
	})
	if err != nil {
		return err
	}
	m.applyLocked(cfg, raw)
	return nil
}

// ---- sources ----------------------------------------------------------------

// SetLeader makes the scheduled polls run only while fn says this replica is the
// leader (Roadmap Phase 48: several replicas must not all apply the same sources).
// A "Sync now" always runs where it was asked. nil = always (a single replica).
func (m *Manager) SetLeader(fn func() bool) {
	m.mu.Lock()
	m.leader = fn
	m.mu.Unlock()
}

func (m *Manager) isLeader() bool {
	m.mu.Lock()
	fn := m.leader
	m.mu.Unlock()
	return fn == nil || fn()
}
