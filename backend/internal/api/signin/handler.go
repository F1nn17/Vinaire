// Package signin is the REST handlers of who may come in: sign-in through Keycloak and its setup (Roadmap Phases 47, 80 and
// 99), groups that become rights (127), the sessions list (48), back-channel logout (124) and "who am I", with the sign-in
// half of the replicas' settings loop (116). An area split off internal/api (docs/adr/split-api-by-area.md): it knows
// nothing of the cluster registry or the audit log, and asks its Host for what it needs of the API.
package signin

import (
	"net/http"
	"sync"
	"time"

	"k8s.io/client-go/kubernetes"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/trustedproxy"
)

// Host is what this area needs of the API it is part of.
type Host interface {
	// RequireRight lets through a caller who may `verb` the virtual resource of vinaire.io; on false the answer has been
	// written. Every handler that reads or changes Vinaire's own configuration asks it first.
	RequireRight(w http.ResponseWriter, r *http.Request, resource, verb string) bool
	// SecureTransport refuses credentials over plain http. On false the answer has been written.
	SecureTransport(w http.ResponseWriter, r *http.Request) bool
	// CallerName is the display name of who asked, for "set up by".
	CallerName(r *http.Request) string
	// Warn logs a warning at most once a minute per key.
	Warn(key, msg string, args ...any)

	Audit(r *http.Request, action, namespace, name string, extra ...any)
	AuditBackground(action, name, identity string, detail map[string]any)
}

// Config is the area's own settings. Unlike the other areas it holds the sign-in manager and the sealed settings store,
// which are what it is about; it has no cluster client of the caller's or of Vinaire's beyond the broker's.
type Config struct {
	Auth *authn.Manager
	// Docs is the sealed document store; nil means unavailable.
	Docs           clusters.DocStore
	TrustedProxies trustedproxy.Set
	// AllowInsecure: an http:// Keycloak on loopback (local development only). AllowHTTPPrivate: the operator's opt-in
	// for plain http on a private network.
	AllowInsecure, AllowHTTPPrivate bool
	// BrokerClientset, BrokerNamespace, BrokerTTL: Vinaire's own identity and the one namespace where the people who sign
	// in through Keycloak get ServiceAccounts (internal/oidcbroker).
	BrokerClientset   kubernetes.Interface
	BrokerNamespace   string
	BrokerTTL         time.Duration
	GroupRolesEnabled bool
	RolePrefix        string
	// Version is the release, answered by "who am I".
	Version string
	// State outlives the Handler: every Handler of one process is given the same one.
	State *State
}

// State is what the handlers of one process share. The zero value is ready.
type State struct {
	// oidcMu serialises the sign-in settings' apply+save in the handlers with the reconcile loop.
	oidcMu  sync.Mutex
	applied oidcApplied

	// pendingErr: a stored configuration that couldn't be switched on yet (Keycloak was down at start); retried in the
	// background.
	mu         sync.Mutex
	pendingErr string

	groupRules groupRolesCache
}

// Handler answers the sign-in routes.
type Handler struct {
	host Host
	cfg  Config
}

// New builds the handlers over host.
func New(host Host, cfg Config) *Handler { return &Handler{host: host, cfg: cfg} }
