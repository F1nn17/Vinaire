// Package safego keeps a panic in a goroutine from ending the process (audit 13, W-2) and keeps its value out of the
// log. The router's middleware (Recoverer, http.go) covers only the goroutine of the request itself: a panic anywhere
// else takes every session, stream and job of the replica with it. Every goroutine Vinaire starts either defers Recover (or a recover of its own that
// calls Report) or is listed, with the reason, in backend/goroutine_rules_test.go.
//
// What is logged: the place (a fixed word), the panic value's TYPE and the stack. Never the value itself — it may
// quote an object of the cluster, a token or a manifest. The one exception is a value raised by Go's own runtime
// (nil map, index out of range, a failed type assertion), whose text holds only numbers and type names. A stack
// holds function names, file lines and argument words, no string contents.
package safego

import (
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"runtime"
	"runtime/debug"
	"sync/atomic"
)

// The places a panic is recovered in: the only values the metric's "where" label can have.
const (
	Search        = "search"
	SearchList    = "search-list"
	AccessReview  = "access-review"
	ClusterStatus = "cluster-status"
	ClusterType   = "cluster-type"
	Discovery     = "discovery"
	ConfigSync    = "config-sync"
	MetricsQuery  = "metrics-query"
	GitOps        = "gitops"
	HelmInstall   = "helm-install"
	HelmRollback  = "helm-rollback"
	HelmIndex     = "helm-index"
	Provision     = "provision"
	PortForward   = "port-forward"
	Stream        = "stream"
	SessionGuard  = "session-guard"
	NodeTerminal  = "node-terminal"
	SessionStore  = "session-store"
	Readiness     = "readiness"
	Informers     = "informers"
	Request       = "request"
)

// Places lists every place.
func Places() []string {
	return []string{Search, SearchList, AccessReview, ClusterStatus, ClusterType, Discovery, ConfigSync, MetricsQuery,
		GitOps, HelmInstall, HelmRollback, HelmIndex, Provision, PortForward, Stream, SessionGuard, NodeTerminal,
		SessionStore, Readiness, Informers, Request}
}

// ErrPanicked is what the caller of a recovered goroutine gets. It says nothing about the panic.
var ErrPanicked = errors.New("internal error")

var observer atomic.Pointer[func(where string)]

// SetObserver is told the place of every recovered panic (the metrics); nil removes it.
func SetObserver(f func(where string)) {
	if f == nil {
		observer.Store(nil)
		return
	}
	observer.Store(&f)
}

// Recover is deferred directly (`defer safego.Recover(safego.Stream)`): it stops a panic and reports it.
func Recover(where string) {
	if v := recover(); v != nil {
		_ = Report(where, v)
	}
}

// Report logs and counts a value a deferred function recovered, and returns ErrPanicked. Call it from that deferred
// function, so that the stack still shows where the panic was.
func Report(where string, v any) error { return report(where, v) }

func report(where string, v any, more ...any) error {
	attrs := append([]any{"where", where, "panic", describe(v), "stack", string(debug.Stack())}, more...)
	slog.Error("recovered from a panic", attrs...)
	if f := observer.Load(); f != nil {
		(*f)(where)
	}
	return ErrPanicked
}

// Go runs f on a goroutine of its own, recovered.
func Go(where string, f func()) {
	go func() {
		defer Recover(where)
		f()
	}()
}

func describe(v any) string {
	if err, ok := v.(runtime.Error); ok {
		t := reflect.TypeOf(err)
		if t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		if t.PkgPath() == "runtime" {
			return err.Error()
		}
	}
	return fmt.Sprintf("a value of type %T", v)
}
