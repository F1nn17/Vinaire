package signin

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/f1nn17/vinaire/backend/internal/api/respond"
	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/oidcbroker"
)

// Groups become rights (Roadmap Phase 127). An administrator saves rules ("people in this provider group get this chart role,
// cluster-wide or in these namespaces"); at every sign-in and renewal through Keycloak the broker makes the person's
// RoleBindings match (internal/oidcbroker/grouproles.go). The rules are Vinaire's own configuration: sealed, changed only under
// the right `update` on auth.vinaire.io, audited, read from the document on every use (a few seconds' cache), so every replica
// follows a change without a restart.

const groupRolesDocName = "group-roles"

type groupRolesDocument struct {
	Rules []oidcbroker.GroupRule `json:"rules"`
}

// groupRolesCacheTTL is how stale a replica's copy of the rules may be: a change made on another replica applies here within it.
const groupRolesCacheTTL = 3 * time.Second

type groupRolesCache struct {
	mu    sync.Mutex
	at    time.Time
	rules []oidcbroker.GroupRule
}

// groupRolesAvailable says whether the feature can work here, and if not, why in words an administrator can act on.
func (h *Handler) groupRolesAvailable() (bool, string) {
	switch {
	case h.cfg.Auth != nil && h.cfg.Auth.Mode == authn.ModeDisabled:
		return false, "sign-in is turned off for this deployment (AUTH_MODE=disabled)"
	case h.cfg.BrokerClientset == nil || h.cfg.BrokerNamespace == "":
		return false, "groups become rights only for people who sign in through Keycloak with a ServiceAccount of their own, which needs Vinaire to run in a cluster"
	case !h.cfg.GroupRolesEnabled:
		return false, "switched off: set the chart value groupRoles.enabled=true (it gives Vinaire the right to bind the reader and viewer roles — nothing wider)"
	case h.cfg.RolePrefix == "":
		return false, "the role prefix is unknown (ROLE_PREFIX, set by the chart)"
	case h.cfg.Docs == nil:
		return false, "there is nowhere to keep the encrypted settings — run Vinaire in a cluster or set VINAIRE_DATA_DIR"
	case !h.cfg.Docs.Encrypted():
		return false, "the settings store is not encrypted (no CLUSTER_STORE_KEY / managed key)"
	}
	return true, ""
}

func (h *Handler) readGroupRules(ctx context.Context) ([]oidcbroker.GroupRule, error) {
	raw, err := h.cfg.Docs.LoadDoc(ctx, groupRolesDocName)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var d groupRolesDocument
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, err
	}
	return d.Rules, nil
}

// GroupRulesSource is what the broker calls at every sign-in and renewal: the saved rules, from a cache of a few seconds. nil when
// the feature is not available (the broker then leaves every binding alone).
func (h *Handler) GroupRulesSource() func(ctx context.Context) ([]oidcbroker.GroupRule, error) {
	if ok, _ := h.groupRolesAvailable(); !ok {
		return nil
	}
	return func(ctx context.Context) ([]oidcbroker.GroupRule, error) {
		c := &h.cfg.State.groupRules
		c.mu.Lock()
		defer c.mu.Unlock()
		if !c.at.IsZero() && time.Since(c.at) < groupRolesCacheTTL {
			return c.rules, nil
		}
		rules, err := h.readGroupRules(ctx)
		if err != nil {
			return nil, err
		}
		c.rules, c.at = rules, time.Now()
		return rules, nil
	}
}

// GroupRolesGet handles GET /api/v1/auth/group-roles: the saved rules and whether they can work here.
func (h *Handler) GroupRolesGet(w http.ResponseWriter, r *http.Request) {
	if !h.host.RequireRight(w, r, "auth", "get") {
		return
	}
	ok, why := h.groupRolesAvailable()
	resp := map[string]any{"available": ok, "reason": why, "roles": oidcbroker.AllowedRoles, "claim": h.groupsClaim(), "rules": []oidcbroker.GroupRule{}}
	if ok {
		rules, err := h.readGroupRules(r.Context())
		if err != nil {
			respond.Error(w, http.StatusInternalServerError, "couldn't read the saved rules: "+err.Error())
			return
		}
		if rules != nil {
			resp["rules"] = rules
		}
	}
	respond.JSON(w, resp)
}

func (h *Handler) groupsClaim() string {
	if h.cfg.Auth == nil || h.cfg.Auth.GroupsClaim == "" {
		return authn.DefaultGroupsClaim
	}
	return h.cfg.Auth.GroupsClaim
}

// GroupRolesPut handles PUT /api/v1/auth/group-roles: it replaces the whole list. Each rule is validated (a role from the fixed
// list, a bounded group name, namespace names) and the change is audited with the rules, which hold no secret.
func (h *Handler) GroupRolesPut(w http.ResponseWriter, r *http.Request) {
	if !h.host.RequireRight(w, r, "auth", "update") {
		return
	}
	if ok, why := h.groupRolesAvailable(); !ok {
		respond.Error(w, http.StatusConflict, why)
		return
	}
	var body groupRolesDocument
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		respond.Error(w, http.StatusBadRequest, `the body must be {"rules":[{"group":"…","role":"reader|viewer","namespaces":["…"]}]}`)
		return
	}
	rules, err := oidcbroker.ValidateRules(body.Rules)
	if err != nil {
		respond.Error(w, http.StatusBadRequest, err.Error())
		return
	}
	doc, _ := json.Marshal(groupRolesDocument{Rules: rules})
	if err := clusters.UpdateDocument(r.Context(), h.cfg.Docs, groupRolesDocName, func([]byte) ([]byte, bool, error) { return doc, true, nil }); err != nil {
		respond.Error(w, http.StatusInternalServerError, "couldn't save the rules: "+err.Error())
		return
	}
	h.cfg.State.groupRules.mu.Lock()
	h.cfg.State.groupRules.at = time.Time{} // this replica reads the new rules at once
	h.cfg.State.groupRules.mu.Unlock()
	h.host.Audit(r, "group-roles-update", "", "", "rules", len(rules), "detail", summarizeRules(rules))
	respond.JSON(w, map[string]any{"rules": rules})
}

// summarizeRules is the audit detail: "group→role[@ns,ns]" for each rule, bounded.
func summarizeRules(rules []oidcbroker.GroupRule) string {
	out := ""
	for i, r := range rules {
		if i > 0 {
			out += "; "
		}
		out += r.Group + "→" + r.Role
		for j, n := range r.Namespaces {
			if j == 0 {
				out += "@"
			} else {
				out += ","
			}
			out += n
		}
		if len(out) > 1500 {
			return out[:1500] + "…"
		}
	}
	return out
}
