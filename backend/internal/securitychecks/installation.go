package securitychecks

// Roadmap Phase 86: checks about THIS installation of Vinaire — how it was configured — rather than about
// the cluster it looks at. They read nothing from a cluster: the facts come from Vinaire's own settings
// (and, for what only the Helm chart knows, from variables the chart sets). Each is a warning with the
// reason and the way to change it; none changes a default, blocks anything or writes anything.

// Installation is what Vinaire knows about its own installation.
type Installation struct {
	AuthMode     string // "token", "oidc" or "disabled"
	CookieSecure bool
	SessionStore string // "memory" or "secret"
	// StaleLimitSeconds: SESSION_STALE_LIMIT, 0 when unset (Roadmap Phase 112). Only meaningful with the secret store.
	StaleLimitSeconds int

	// Chart: the Helm chart said how it was installed (INSTALL_* variables), so the next two fields are known.
	Chart         bool
	AuditOnVolume bool // the audit log is on a persistent volume
	NetworkPolicy bool // the chart's NetworkPolicy is on
	// NetworkPolicyOpen: it is on but ingressFrom is empty, so it lets any source in (Roadmap Phase 103)
	NetworkPolicyOpen bool
	// GroupRolesNoPolicy: groupRoles is on but the admission policy that limits Vinaire's delete right to its own bindings is not
	// in place (Roadmap Phase 128, VNR-17)
	GroupRolesNoPolicy bool

	// ConfigMaxStalenessSeconds: CONFIG_MAX_STALENESS, 0 when off (Roadmap VAI-07).
	ConfigMaxStalenessSeconds int

	HTTPKeycloakAllowed bool     // OIDC_ALLOW_HTTP_PRIVATE_NETWORK
	DevOptOuts          []string // names of the development-only switches that are on
	StoreUnencrypted    bool     // the cluster registry is kept unencrypted
	// BroadTrustedProxies: entries of trustedProxies wider than one small subnet (Roadmap Phase 96)
	BroadTrustedProxies []string
	// ForwardedForIgnored: trustForwardedFor is on but no trusted proxy is named, so X-Forwarded-For is ignored (Roadmap Phase 102)
	ForwardedForIgnored bool
	// NodeTerminal: the SSH terminal on the nodes is on; NodeTerminalCIDRs: the networks it is limited to ("" = none)
	NodeTerminal      bool
	NodeTerminalCIDRs string
	// UnlistedProxy: since this replica started, a signed-in browser showed an https page of this host on a request
	// Vinaire saw as plain http (Roadmap Phase 172)
	UnlistedProxy bool
}

func installationCheck(test func(i *Installation) (detail string, flagged bool)) func(*Snapshot) []Finding {
	return func(s *Snapshot) []Finding {
		if s.Installation == nil {
			return nil
		}
		if detail, flagged := test(s.Installation); flagged {
			return []Finding{{Kind: "Installation", Name: "vinaire", Detail: detail}}
		}
		return nil
	}
}

func init() {
	Checks = append(Checks,
		Check{
			ID: "inst-auth-disabled", Category: "This installation", Severity: High,
			Title:       "Sign-in is switched off",
			Description: "With AUTH_MODE=disabled nobody signs in and every request uses Vinaire's own credentials, so anyone who can reach the address can do what Vinaire can.",
			Remediation: "Set authMode to token or oidc in the chart's values (disabled is for a local test cluster only).",
			Needs:       []string{"installation"},
			Run: installationCheck(func(i *Installation) (string, bool) {
				return "authMode=disabled", i.AuthMode == "disabled"
			}),
		},
		Check{
			ID: "inst-dev-optouts", Category: "This installation", Severity: High,
			Title:       "A development-only switch is on",
			Description: "One of the switches that turn off a safety check for local development is set (plain http for git, Keycloak, SSH credentials, Vault or a pasted sign-in token, or AUTH_BREAK_GLASS_TOKEN_LOGIN, which lets a pasted token in although an administrator turned that off). They are never meant for a real deployment; a home network without TLS is the one accepted exception (AUTH_ALLOW_INSECURE_TOKEN_LOGIN), and it still shows as a warning here.",
			Remediation: "Remove the variable named below from the deployment's environment.",
			Needs:       []string{"installation"},
			Run: func(s *Snapshot) []Finding {
				if s.Installation == nil {
					return nil
				}
				var out []Finding
				for _, n := range s.Installation.DevOptOuts {
					out = append(out, Finding{Kind: "Installation", Name: "vinaire", Detail: n})
				}
				return out
			},
		},
		Check{
			ID: "inst-store-unencrypted", Category: "This installation", Severity: High,
			Title:       "The cluster registry is stored unencrypted",
			Description: "Vinaire keeps the credentials of the clusters it manages in a Secret. Without a key it cannot seal them, so anyone who can read that Secret reads the credentials.",
			Remediation: "Let the chart manage the key Secret (rbac.clusterManagement.create=true, the default), or set CLUSTER_STORE_KEY, or use a key provider (keyProvider.type=vault).",
			Needs:       []string{"installation"},
			Run: installationCheck(func(i *Installation) (string, bool) {
				return "the registry's Secret is not encrypted", i.StoreUnencrypted
			}),
		},
		Check{
			ID: "inst-forwardedfor-ignored", Category: "This installation", Severity: Low,
			Title:       "X-Forwarded-For is ignored, so everyone behind a proxy shares one login limit",
			Description: "trustForwardedFor is on, but no proxy is named under trustedProxies, so Vinaire does not believe the header (any client could write it) and counts failed logins by the address of the connection. Behind one ingress that is the ingress's address: everybody shares one per-address limit, and a few failed logins can lock the rest out for a while.",
			Remediation: "Name your reverse proxy's own address under trustedProxies in the chart's values (the address Vinaire sees it connect from), or set trustForwardedFor to false if you have no proxy.",
			Needs:       []string{"installation"},
			Run: installationCheck(func(i *Installation) (string, bool) {
				return "trustForwardedFor=true with an empty trustedProxies", i.ForwardedForIgnored
			}),
		},
		Check{
			ID: "inst-proxies-broad", Category: "This installation", Severity: Medium,
			Title:       "A wide range of addresses is trusted as a reverse proxy",
			Description: "Vinaire believes X-Forwarded-Proto: https from every address in trustedProxies. If that covers more than your proxy — a whole pod network, a private /16 — any pod or machine in it can claim https and have a password, a token or an SSH key accepted over plain http.",
			Remediation: "List only the address your reverse proxy connects from (a /32 or /128, or a small subnet nobody else is in) under trustedProxies in the chart's values; check which address Vinaire sees with the message Vinaire gives when it refuses a credential.",
			Needs:       []string{"installation"},
			Run: func(s *Snapshot) []Finding {
				if s.Installation == nil {
					return nil
				}
				var out []Finding
				for _, p := range s.Installation.BroadTrustedProxies {
					out = append(out, Finding{Kind: "Installation", Name: "vinaire", Detail: p})
				}
				return out
			},
		},
		Check{
			ID: "inst-cookie-insecure", Category: "This installation", Severity: Medium,
			Title:       "The session cookie may travel over plain http",
			Description: "cookie.secure=false lets the browser send the session cookie without TLS, where anyone on the path can read it. It is only right for a home server reached over a private address without a certificate.",
			Remediation: "Put Vinaire behind HTTPS and set cookie.secure=true (the default).",
			Needs:       []string{"installation"},
			Run: installationCheck(func(i *Installation) (string, bool) {
				return "cookie.secure=false", !i.CookieSecure && i.AuthMode != "disabled"
			}),
		},
		Check{
			ID: "inst-proxy-unlisted", Category: "This installation", Severity: Medium,
			Title:       "Vinaire is opened over https but sees the requests as plain http",
			Description: "A signed-in browser showed an https page of this address on a request that reached Vinaire as plain http, so a TLS proxy stands in front that Vinaire does not know. Without the Secure session cookie it then takes http://<the same host> for this site too. This is noted per replica since it started, so another replica, or this one after a restart, may not show it yet; anyone signed in can also cause it on purpose.",
			Remediation: "List the proxy's own address under trustedProxies in the chart's values (and have it send X-Forwarded-Proto), or set cookie.secure=true.",
			Needs:       []string{"installation"},
			Run: installationCheck(func(i *Installation) (string, bool) {
				return "an https Origin on a plain-http request", i.UnlistedProxy
			}),
		},
		Check{
			ID: "inst-http-keycloak", Category: "This installation", Severity: Medium,
			Title:       "Keycloak may be reached over plain http",
			Description: "keycloak.allowHttpPrivateNetwork lets Vinaire talk to Keycloak, and an administrator type the Keycloak password, over http on a private network. Anyone on that network can read it.",
			Remediation: "Give Keycloak a certificate and an https address, then set keycloak.allowHttpPrivateNetwork=false (the default).",
			Needs:       []string{"installation"},
			Run: installationCheck(func(i *Installation) (string, bool) {
				return "OIDC_ALLOW_HTTP_PRIVATE_NETWORK=true", i.HTTPKeycloakAllowed
			}),
		},
		Check{
			ID: "inst-audit-ephemeral", Category: "This installation", Severity: Medium,
			Title:       "The audit log is lost when the pod restarts",
			Description: "The audit file is kept in the pod's own temporary storage. Every action is also a line in the container's log, but if nothing collects that log, the history goes with the pod.",
			Remediation: "Turn on audit.persistence.enabled in the chart's values, or ship the container's stdout to your log system.",
			Needs:       []string{"installation", "installation-chart"},
			Run: installationCheck(func(i *Installation) (string, bool) {
				return "audit.persistence.enabled=false", !i.AuditOnVolume
			}),
		},
		Check{
			ID: "inst-session-memory", Category: "This installation", Severity: Low,
			Title:       "Sessions live in the pod's memory",
			Description: "With the memory session store everyone is signed out whenever Vinaire restarts, and a second replica could not share the sessions.",
			Remediation: "Set sessions.store=secret (or auto) in the chart's values; the sessions are then kept sealed in a Secret.",
			Needs:       []string{"installation"},
			Run: installationCheck(func(i *Installation) (string, bool) {
				return "sessions.store=memory", i.SessionStore == "memory" && i.AuthMode != "disabled"
			}),
		},
		Check{
			ID: "inst-session-stale-unlimited", Category: "This installation", Severity: Low,
			Title:       "A replica cut off from the Kubernetes API keeps honouring sessions without a time limit",
			Description: "The shared session store has no sessions.staleLimit, so a replica that cannot read the sessions' Secret goes on admitting the sessions it last saw for as long as the outage lasts; a session revoked meanwhile on another replica is honoured there until the API is back. This is the availability-first default, not a fault.",
			Remediation: "Set sessions.staleLimit (e.g. 1m) in the chart's values where a revoke must hold through an outage: past it the replica refuses every session until it can read the Secret again.",
			Needs:       []string{"installation"},
			Run: installationCheck(func(i *Installation) (string, bool) {
				return "sessions.staleLimit is empty", i.SessionStore == "secret" && i.AuthMode != "disabled" && i.StaleLimitSeconds == 0
			}),
		},
		Check{
			ID: "inst-config-staleness-unbounded", Category: "This installation", Severity: Low,
			Title:       "A replica that cannot refresh its saved security settings keeps running the old ones without a time limit",
			Description: "configMaxStaleness is empty, so a replica that cannot read the sealed settings (or cannot apply them, for example a Keycloak it cannot reach) goes on with the last settings it applied for as long as the outage lasts: a sign-in policy changed meanwhile on another replica does not reach it. This is the availability-first default, not a fault.",
			Remediation: "Set configMaxStaleness (e.g. 2m) in the chart's values where a policy change must hold everywhere: past it the replica leaves the Service (/readyz) and refuses new sign-ins until it can refresh; sessions that already exist are not touched.",
			Needs:       []string{"installation"},
			Run: installationCheck(func(i *Installation) (string, bool) {
				return "configMaxStaleness is empty", i.AuthMode != "disabled" && i.ConfigMaxStalenessSeconds == 0
			}),
		},
		Check{
			ID: "inst-networkpolicy-open", Category: "This installation", Severity: Low,
			Title:       "The NetworkPolicy lets any source reach Vinaire",
			Description: "networkPolicy.enabled is on but networkPolicy.ingressFrom is empty, so the policy opens Vinaire's port to every source that can reach the pod: it limits what Vinaire may reach, not who may reach Vinaire.",
			Remediation: "List who may reach Vinaire under networkPolicy.ingressFrom in the chart's values, e.g. the ingress controller's namespace.",
			Needs:       []string{"installation"},
			Run: installationCheck(func(i *Installation) (string, bool) {
				return "networkPolicy.ingressFrom is empty", i.NetworkPolicyOpen
			}),
		},
		Check{
			ID: "inst-grouproles-no-policy", Category: "This installation", Severity: Medium,
			Title:       "Group rights are on without the admission policy that limits Vinaire's delete right",
			Description: "groupRoles is on, so Vinaire's own ServiceAccount may delete RoleBindings and ClusterRoleBindings. Kubernetes RBAC cannot limit delete to the objects Vinaire made, so only Vinaire's code does: if Vinaire were compromised it could remove any binding in the cluster (system controllers, administrators). Creating bindings is already limited to the reader and viewer roles.",
			Remediation: "Use a cluster with Kubernetes 1.30+ and leave groupRoles.admissionPolicy on auto (or true), so the chart installs the ValidatingAdmissionPolicy; or enforce the same rule with Kyverno or Gatekeeper (only bindings named vinaire-gr-* with the label app.kubernetes.io/managed-by=vinaire) and set groupRoles.admissionPolicy to false.",
			Needs:       []string{"installation", "installation-chart"},
			Run: installationCheck(func(i *Installation) (string, bool) {
				return "groupRoles.enabled without an admission policy", i.GroupRolesNoPolicy
			}),
		},
		Check{
			ID: "inst-node-terminal", Category: "This installation", Severity: Medium,
			Title:       "The SSH terminal on the nodes is on",
			Description: "Whoever may create nodes can open an SSH shell from Vinaire with an SSH login they type, at an address a Node object names. Those addresses are written by whoever creates the Node, so without nodeTerminal.allowedCIDRs Vinaire can be pointed at any host it can reach.",
			Remediation: "Set nodeTerminal.allowedCIDRs in the chart's values to the nodes' own networks, or turn nodeTerminal.enabled off if you don't use it.",
			Needs:       []string{"installation"},
			Run: installationCheck(func(i *Installation) (string, bool) {
				if i.NodeTerminalCIDRs == "" {
					return "nodeTerminal.enabled=true, nodeTerminal.allowedCIDRs is empty", i.NodeTerminal
				}
				return "nodeTerminal.enabled=true, limited to " + i.NodeTerminalCIDRs, i.NodeTerminal
			}),
		},
		Check{
			ID: "inst-no-networkpolicy", Category: "This installation", Severity: Low,
			Title:       "Vinaire has no NetworkPolicy of its own",
			Description: "Without one, any pod in the cluster can reach Vinaire and Vinaire can reach anything. Vinaire holds credentials and can run commands in pods, so it is worth limiting.",
			Remediation: "Turn on networkPolicy.enabled in the chart's values (your CNI must enforce NetworkPolicy) and list who may reach Vinaire under networkPolicy.ingressFrom.",
			Needs:       []string{"installation", "installation-chart"},
			Run: installationCheck(func(i *Installation) (string, bool) {
				return "networkPolicy.enabled=false", !i.NetworkPolicy
			}),
		},
	)
}
