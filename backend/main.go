package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5/middleware"
	"golang.org/x/time/rate"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	metricsclientset "k8s.io/metrics/pkg/client/clientset/versioned"
	gatewayclientset "sigs.k8s.io/gateway-api/pkg/client/clientset/versioned"

	"github.com/f1nn17/vinaire/backend/internal/api"
	"github.com/f1nn17/vinaire/backend/internal/api/nodes"
	"github.com/f1nn17/vinaire/backend/internal/audit"
	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/backup"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/config"
	"github.com/f1nn17/vinaire/backend/internal/gitops"
	"github.com/f1nn17/vinaire/backend/internal/helm"
	"github.com/f1nn17/vinaire/backend/internal/k8s"
	"github.com/f1nn17/vinaire/backend/internal/keyprovider"
	"github.com/f1nn17/vinaire/backend/internal/leader"
	"github.com/f1nn17/vinaire/backend/internal/metrics"
	"github.com/f1nn17/vinaire/backend/internal/netguard"
	"github.com/f1nn17/vinaire/backend/internal/originrule"
	"github.com/f1nn17/vinaire/backend/internal/provision"
	"github.com/f1nn17/vinaire/backend/internal/redisstore"
	"github.com/f1nn17/vinaire/backend/internal/safego"
	"github.com/f1nn17/vinaire/backend/internal/stream"
	"github.com/f1nn17/vinaire/backend/internal/tracing"
	"github.com/f1nn17/vinaire/backend/internal/trustedproxy"
)

// writeRateLimit/writeRateBurst bound the three Phase 9 write endpoints
// (Roadmap Phase 17) — generous enough that normal interactive use (a
// restart here, a rollback there) never trips it, tight enough that a
// scripted hammering of the endpoint gets a real 429 within a few requests.
const (
	writeRateLimit = rate.Limit(1) // 1/sec sustained, per identity
	writeRateBurst = 5
)

const shutdownTimeout = 5 * time.Second

func main() {
	var logLevel slog.LevelVar
	if err := logLevel.UnmarshalText([]byte(os.Getenv("LOG_LEVEL"))); err != nil {
		logLevel.Set(slog.LevelInfo)
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: &logLevel})))

	cfg := config.Load()
	if cfg.SessionStaleLimitErr != "" {
		slog.Error("invalid configuration", "error", cfg.SessionStaleLimitErr)
		os.Exit(1)
	}
	configMaxStaleness, err := parseConfigMaxStaleness(os.Getenv("CONFIG_MAX_STALENESS"), configSyncInterval())
	if err != nil {
		slog.Error("invalid configuration", "error", err)
		os.Exit(1)
	}
	if !authn.ValidUsernameClaim(cfg.OIDCUsernameClaim) {
		slog.Error("invalid configuration", "error", "OIDC_USERNAME_CLAIM must be a claim name: letters, digits and . _ : / - only, at most 64 characters")
		os.Exit(1)
	}
	extraScopes, err := authn.ParseExtraScopes(cfg.OIDCExtraScopes)
	if err != nil {
		slog.Error("invalid configuration", "error", err)
		os.Exit(1)
	}
	if !authn.ValidGroupsClaim(cfg.OIDCGroupsClaim) {
		slog.Error("invalid configuration", "error", "OIDC_GROUPS_CLAIM must be a claim name: letters, digits and . _ : / - only, at most 64 characters")
		os.Exit(1)
	}
	if err := config.ValidateCORSOrigins(cfg.CORSAllowedOrigins); err != nil {
		slog.Error("invalid configuration", "error", err)
		os.Exit(1)
	}

	forwardDomain, err := forwardDomainFor(cfg)
	if err != nil {
		slog.Error("invalid configuration", "error", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	registry, hubRegistry := buildClusterRegistry(ctx, cfg)

	// Unlike the per-cluster clients below, a misconfigured AUTH_MODE=oidc
	// is fatal at boot — this phase's own risk note: fail loudly here, not
	// silently break every login later.
	auth, err := authn.NewManager(ctx, authn.ManagerConfig{
		AuthMode:          cfg.AuthMode,
		CookieSecure:      cfg.CookieSecure,
		CookieSameSite:    cfg.CookieSameSite,
		FrontendURL:       cfg.FrontendURL,
		OIDCIssuerURL:     cfg.OIDCIssuerURL,
		OIDCClientID:      cfg.OIDCClientID,
		OIDCClientSecret:  cfg.OIDCClientSecret,
		OIDCRedirectURL:   cfg.OIDCRedirectURL,
		OIDCUsernameClaim: cfg.OIDCUsernameClaim,
		OIDCGroupsClaim:   cfg.OIDCGroupsClaim,
		OIDCOfflineAccess: cfg.OIDCOfflineAccess,
		OIDCExtraScopes:   extraScopes,

		SessionMaxTTL:     cfg.SessionMaxTTL,
		SessionTokenTTL:   cfg.SessionTokenTTL,
		TrustForwardedFor: cfg.TrustForwardedFor,
	})
	if err != nil {
		slog.Error("auth provider initialization failed", "auth_mode", cfg.AuthMode, "error", err)
		os.Exit(1)
	}
	if auth.Mode == authn.ModeToken {
		// a pasted token must be accepted by the cluster before it gets a session
		auth.ValidateToken = tokenValidator(registry)
		auth.ResolveUsername = tokenUsername(registry)
	}
	if auth.Mode != authn.ModeDisabled {
		// a session's credential is accepted by the cluster that validated it, and is not sent to any other registered cluster
		auth.LoginCluster = func() string {
			if d := registry.Default(); d != nil {
				return d.Name
			}
			return ""
		}
		// SESSION_TOKEN_ALL_CLUSTERS=true: the identity is valid on every registered cluster (for example an OIDC ID token
		// that all their API servers trust), so the credential may be presented to all of them. Off by default.
		auth.TokenAcrossClusters = os.Getenv("SESSION_TOKEN_ALL_CLUSTERS") == "true"
		// Pasted-token sign-in over plain http. AUTH_ALLOW_INSECURE_TOKEN_LOGIN is the documented switch for a home
		// network without TLS; PROVISION_ALLOW_INSECURE keeps unlocking it as it did before. It relaxes nothing else:
		// requireSecureTransport (cluster credentials, SSH, kubeconfig, Keycloak admin) is not affected.
		auth.AllowInsecureLogin = os.Getenv("AUTH_ALLOW_INSECURE_TOKEN_LOGIN") == "true" || os.Getenv("PROVISION_ALLOW_INSECURE") == "true"
		// Emergency way back in when an administrator turned pasting a token off and Keycloak is down. Off by default.
		auth.BreakGlassTokenLogin = os.Getenv("AUTH_BREAK_GLASS_TOKEN_LOGIN") == "true"
		if auth.BreakGlassTokenLogin {
			slog.Error("AUTH_BREAK_GLASS_TOKEN_LOGIN=true: signing in with a pasted token is allowed even where an administrator turned it off (Keycloak/MFA only is NOT enforced). Remove it once Keycloak is back")
		}
		if os.Getenv("AUTH_ALLOW_INSECURE_TOKEN_LOGIN") == "true" {
			slog.Warn("AUTH_ALLOW_INSECURE_TOKEN_LOGIN=true: a pasted token is accepted over plain http; anyone who can sniff the network can read it. Use only on a trusted home network")
		}
	}
	if auth.Mode == authn.ModeDisabled {
		// the server always listens on every interface (":" + PORT), so the listener is never loopback-only
		slog.Error("AUTH_MODE=disabled: every request runs with Vinaire's own Kubernetes identity and the listener is not loopback-only; anyone who can reach it has those rights", "port", cfg.Port)
	}
	slog.Info("auth provider initialized", "mode", auth.Mode)

	// Cluster management via the web UI. The registry of added clusters is
	// sealed (AES-GCM) and persisted in a Secret in this backend's own
	// namespace when running in-cluster, or in an encrypted file under
	// VINAIRE_DATA_DIR when running on a home machine/server (Roadmap
	// Phase 34). With neither, cluster management is unavailable. Loaded now
	// so clusters added in a previous run survive this restart.
	clusterStore, clusterStoreOK := buildClusterStore(ctx, cfg)
	// What /readyz checks (Roadmap Phase 116): the Kubernetes API when running in-cluster, and the sessions' Secret.
	var readyChecks []readyCheck
	if _, inCluster := clusterStore.(*clusters.SecretStore); inCluster && clusterStoreOK {
		readyChecks = append(readyChecks, kubernetesAPICheck(registry))
	}
	// Roadmap Phase 48: sessions shared by every replica (and surviving a restart).
	switch cfg.SessionStore {
	case "memory":
	case "secret":
		ss, isSecret := clusterStore.(*clusters.SecretStore)
		if auth.Mode == authn.ModeDisabled {
			slog.Info("SESSION_STORE=secret has no effect with AUTH_MODE=disabled (there are no sessions)")
			break
		}
		if !clusterStoreOK || !isSecret {
			slog.Error("SESSION_STORE=secret needs Vinaire to run in a cluster (it keeps the sessions in a Secret of its own namespace)")
			os.Exit(1)
		}
		backend, sealer, sealed := ss.SessionBackend()
		if !sealed {
			slog.Error("SESSION_STORE=secret needs an encryption key — set CLUSTER_STORE_KEY or let Vinaire manage the Secret vinaire-clusters-key; a session holds a Kubernetes token and is never stored unsealed")
			os.Exit(1)
		}
		shared := authn.NewSharedStore(backend, sealer)
		shared.SetStaleLimit(cfg.SessionStaleLimit)
		shared.StartJanitor(ctx)
		auth.UseStore(shared)
		readyChecks = append(readyChecks, sessionStoreCheck(backend))
		slog.Info("sessions are kept in a sealed Secret, shared by every replica")
	case "redis":
		// Roadmap Phase 125: sessions sealed in a Redis the operator names, for more sessions than one Secret holds.
		if auth.Mode == authn.ModeDisabled {
			slog.Info("SESSION_STORE=redis has no effect with AUTH_MODE=disabled (there are no sessions)")
			break
		}
		if cfg.RedisConfigErr != "" {
			slog.Error("invalid Redis configuration", "error", cfg.RedisConfigErr)
			os.Exit(1)
		}
		withSealer, ok := clusterStore.(interface {
			SessionSealer() (*clusters.Cipher, bool)
		})
		if !clusterStoreOK || !ok {
			slog.Error("SESSION_STORE=redis needs the encrypted store of Vinaire's own settings (run in a cluster, or set VINAIRE_DATA_DIR): the sessions are sealed with its key")
			os.Exit(1)
		}
		sealer, sealed := withSealer.SessionSealer()
		if !sealed {
			slog.Error("SESSION_STORE=redis needs an encryption key — set CLUSTER_STORE_KEY or let Vinaire manage the Secret vinaire-clusters-key; a session holds a Kubernetes token and is never stored unsealed")
			os.Exit(1)
		}
		backend, err := redisstore.Connect(ctx, redisstore.Options{
			Addr: cfg.RedisAddr, SentinelAddrs: cfg.RedisSentinelAddrs, SentinelMaster: cfg.RedisSentinelMaster,
			SentinelPassword: redisstore.Secret(cfg.RedisSentinelPassword), Username: cfg.RedisUsername, Password: redisstore.Secret(cfg.RedisPassword), DB: cfg.RedisDB,
			AllowInsecure: cfg.RedisAllowInsecure, CAFile: cfg.RedisCAFile, ServerName: cfg.RedisServerName,
			KeyPrefix: cfg.RedisKeyPrefix, MaxSessions: cfg.RedisMaxSessions,
		})
		if err != nil {
			// never a silent fall back to memory or to the Secret: another replica may hold the sessions elsewhere
			slog.Error("SESSION_STORE=redis: can't use the Redis", "error", err)
			os.Exit(1)
		}
		if cfg.RedisAllowInsecure {
			slog.Warn("REDIS_ALLOW_INSECURE=true: the sessions' Redis is spoken to without TLS — development only")
		}
		shared := authn.NewSharedStore(backend, sealer)
		shared.SetStaleLimit(cfg.SessionStaleLimit)
		shared.StartJanitor(ctx)
		auth.UseStore(shared)
		readyChecks = append(readyChecks, sessionStoreCheck(backend))
		slog.Info("sessions are kept sealed in Redis, shared by every replica", "addr", cfg.RedisAddr, "sentinels", cfg.RedisSentinelAddrs, "master", cfg.RedisSentinelMaster)
	default:
		slog.Error("unknown SESSION_STORE (want memory, secret or redis)", "value", cfg.SessionStore)
		os.Exit(1)
	}
	if !clusterStoreOK {
		slog.Info("cluster management via the web UI is unavailable (not running in-cluster and VINAIRE_DATA_DIR is not set)")
	} else if stored, err := clusterStore.Load(ctx); err != nil {
		slog.Warn("failed to load persisted clusters", "error", err)
	} else {
		for _, sc := range stored {
			entry, err := clusters.EntryFromStored(sc)
			if err != nil {
				slog.Warn("failed to restore persisted cluster", "cluster", sc.Name, "error", err)
				continue
			}
			registry.AddDynamic(entry)
			slog.Info("restored persisted cluster", "cluster", sc.Name)
		}
	}

	workloadsHandler := api.NewHandler(registry, auth, api.ObservabilityConfig{
		PrometheusURL:   cfg.PrometheusURL,
		LokiURL:         cfg.LokiURL,
		AlertmanagerURL: cfg.AlertmanagerURL,
	})
	workloadsHandler.Guard = stream.Guard // the port-forward proxy's connections end as the other streams do
	workloadsHandler.ForwardHosts = forwardDomain
	if forwardDomain.Enabled() {
		slog.Info("forwarded apps are served on hosts of their own; Vinaire's cookies now carry the __Host- prefix", "domain", forwardDomain.String())
	}
	workloadsHandler.Audit = audit.NewLogger(cfg.AuditLogPath)
	// AUDIT_CHAIN_KEY (optional, kept outside the audit volume) turns the audit hash chain into an HMAC (Roadmap Phase 123)
	if k := os.Getenv("AUDIT_CHAIN_KEY"); k != "" {
		if len(k) < 16 {
			slog.Error("AUDIT_CHAIN_KEY is too short: use at least 16 characters (a random 32-byte value is best)")
			os.Exit(1)
		}
		workloadsHandler.Audit.SetChainKey([]byte(k))
	}
	if clusterStoreOK {
		workloadsHandler.ClusterStore = clusterStore
	}
	workloadsHandler.DiscoveryPaths = cfg.DiscoveryKubeconfigPaths

	// Roadmap Phase 29: GitOps. Its configuration (modes, sources and their
	// tokens) is a sealed document next to the cluster registry, so it needs the
	// same store; without one GitOps is unavailable. Git is fetched through the
	// guarded HTTP client (no loopback/link-local targets).
	if os.Getenv("GITOPS_ALLOW_INSECURE_GIT") == "true" {
		gitops.AllowInsecureGit = true // local development only: plain http://, loopback
		slog.Warn("GITOPS_ALLOW_INSECURE_GIT is set: git sources may use http:// on loopback. Never set this on a real deployment.")
	}
	var gitopsDocs clusters.DocStore
	if ds, ok := clusterStore.(clusters.DocStore); ok && clusterStoreOK {
		gitopsDocs = ds
	}
	var devGit *http.Client
	if gitops.AllowInsecureGit {
		devGit = netguard.Client(netguard.Options{AllowLoopback: true, Timeout: 2 * time.Minute, EgressAllow: netguard.EgressAllowlist()})
	}
	gitMax := gitops.DefaultMaxCloneBytes
	if v := os.Getenv("GITOPS_MAX_CLONE_BYTES"); v != "" {
		n, perr := strconv.ParseInt(v, 10, 64)
		if perr != nil || n <= 0 {
			slog.Error("GITOPS_MAX_CLONE_BYTES must be a positive number of bytes", "value", v)
			os.Exit(1)
		}
		gitMax = n
	}
	gitops.InstallTransportLimited(netguard.Client(netguard.Options{Timeout: 2 * time.Minute, EgressAllow: netguard.EgressAllowlist()}), devGit, gitMax)
	workloadsHandler.AuthDocs = gitopsDocs
	// Roadmap Phase 80: people who sign in through Keycloak can be given a ServiceAccount of their own, in one
	// namespace, using Vinaire's own in-cluster identity (the chart grants a Role there and nowhere else).
	if ss, ok := clusterStore.(*clusters.SecretStore); ok && clusterStoreOK {
		workloadsHandler.BrokerClientset = ss.Clientset()
		workloadsHandler.BrokerNamespace = os.Getenv("OIDC_USER_NAMESPACE")
		workloadsHandler.BrokerTTL = cfg.SessionMaxTTL
	}
	workloadsHandler.RolePrefix = os.Getenv("ROLE_PREFIX")
	workloadsHandler.GroupRolesEnabled = os.Getenv("GROUP_ROLES_ENABLED") == "true"
	// Roadmap Phase 96: which reverse proxies' X-Forwarded-Proto is believed. A list that cannot be read is fatal — silently
	// trusting nobody would break every sign-in behind the proxy, silently trusting everybody would be worse.
	proxies, proxyWarnings, err := trustedproxy.Parse(cfg.TrustedProxies)
	if err != nil {
		slog.Error("TRUSTED_PROXIES is not valid", "error", err)
		os.Exit(1)
	}
	for _, w := range proxyWarnings {
		slog.Warn("TRUSTED_PROXIES names a wide range: any address in it can claim https with a forged X-Forwarded-Proto. List your proxy's own address.", "range", w)
	}
	workloadsHandler.TrustedProxies = proxies
	auth.TrustedProxies = proxies // before the server starts: the login throttle reads X-Forwarded-For only from these
	if cfg.TrustForwardedFor && proxies.Empty() {
		slog.Warn("TRUST_FORWARDED_FOR is on but TRUSTED_PROXIES is empty: X-Forwarded-For is ignored and logins are counted per connection address. List your proxy in trustedProxies.")
	}
	workloadsHandler.Install = installationFacts(cfg, proxies)
	workloadsHandler.UnlistedProxy = &originrule.Sighting{}
	workloadsHandler.Version = versionFromEnv()
	if os.Getenv("OIDC_ALLOW_HTTP_PRIVATE_NETWORK") == "true" {
		workloadsHandler.OIDCAllowHTTPPrivate = true
		slog.Warn("OIDC_ALLOW_HTTP_PRIVATE_NETWORK is set: Keycloak may be reached over plain http, and its administrator's password may be sent over plain http, on a private network. Use it for a home server without a certificate; never across the internet.")
	}
	if os.Getenv("OIDC_ALLOW_INSECURE") == "true" {
		workloadsHandler.OIDCAllowInsecure = true // local development only: an http:// Keycloak on loopback
		slog.Warn("OIDC_ALLOW_INSECURE is set: the Keycloak setup may use http:// on loopback. Never set this on a real deployment.")
	}
	workloadsHandler.GitOps = gitops.NewManager(gitopsDocs, registry, gitops.GitFetcher{}, workloadsHandler.AuditBackground)
	// Roadmap Phase 48: with several replicas only the elected one polls git.
	if os.Getenv("LEADER_ELECTION") == "true" {
		if ss, ok := clusterStore.(*clusters.SecretStore); ok && clusterStoreOK {
			id, _ := os.Hostname()
			workloadsHandler.GitOps.SetLeader(leader.Run(ctx, ss.Clientset(), ss.Namespace(), id).IsLeader)
		} else {
			slog.Warn("LEADER_ELECTION=true needs Vinaire to run in a cluster — ignored")
		}
	}
	if err := workloadsHandler.GitOps.Start(ctx); err != nil {
		slog.Error("gitops: couldn't load its configuration — it stays off", "error", err)
	}
	// Roadmap VAI-07: with CONFIG_MAX_STALENESS a replica that cannot refresh its saved security settings leaves the Service
	// and refuses new sign-ins until it can (sessions that already exist are not touched).
	workloadsHandler.ConfigMaxStaleness = configMaxStaleness
	if configMaxStaleness > 0 {
		auth.SettingsStale = workloadsHandler.ConfigStale
		readyChecks = append(readyChecks, configFreshnessCheck(workloadsHandler.ConfigFreshness))
		slog.Info("CONFIG_MAX_STALENESS is set: a replica that cannot refresh its security settings leaves the Service and refuses new sign-ins", "limit", configMaxStaleness)
	}
	workloadsHandler.SignIn().RestoreOIDC(ctx) // Roadmap Phase 47: a saved Keycloak sign-in comes back after a restart
	// Roadmap Phase 116: with several replicas the saved settings (clusters, Keycloak sign-in, GitOps) are re-read
	// on a timer, so a change made through one replica reaches the others.
	workloadsHandler.StartConfigSync(ctx, configSyncInterval())
	safego.Go(safego.ClusterType, func() { detectClusterTypes(ctx, registry) })
	writeLimiter := api.NewWriteRateLimiter(writeRateLimit, writeRateBurst)

	// Roadmap Phase 30: node provisioning (SSH). In-memory job registry; the
	// WebSocket streams a run's progress to the Add-node dialog.
	workloadsHandler.Provisions = provision.NewRegistry()
	if path := os.Getenv("KUBEADM_CONFIG"); path != "" {
		if kc, err := provision.LoadKubeadmConfig(path); err != nil {
			slog.Error("KUBEADM_CONFIG is invalid — using the built-in kubeadm configuration", "path", path, "error", err)
		} else {
			provision.Configure(kc)
		}
	}
	workloadsHandler.ProvisionAllowInsecure = os.Getenv("PROVISION_ALLOW_INSECURE") == "true"
	workloadsHandler.NodeTerminalEnabled = os.Getenv("NODE_TERMINAL_ENABLED") == "true"
	nodeTerminalCIDRs, err := nodes.ParseNodeTerminalCIDRs(os.Getenv("NODE_TERMINAL_ALLOWED_CIDRS"))
	if err != nil {
		slog.Error("invalid NODE_TERMINAL_ALLOWED_CIDRS", "error", err)
		os.Exit(1)
	}
	workloadsHandler.NodeTerminalCIDRs = nodeTerminalCIDRs

	// Roadmap Phase 28: the Helm catalog. Its repositories come only from
	// configuration (catalog.json built in, or CATALOG_CONFIG), never from a request.
	catalogCfg := helm.DefaultConfig()
	if path := os.Getenv("CATALOG_CONFIG"); path != "" {
		if c, err := helm.LoadConfig(path); err != nil {
			slog.Error("CATALOG_CONFIG is invalid — using the built-in catalog", "path", path, "error", err)
		} else {
			catalogCfg = c
		}
	}
	// Roadmap Phase 59: the operator's own install recipes, on top of the built-in ones.
	if path := os.Getenv("CATALOG_RECIPES"); path != "" {
		if n, err := helm.LoadExtraRecipes(path); err != nil {
			slog.Error("CATALOG_RECIPES is invalid — using the built-in recipes only", "path", path, "error", err)
		} else {
			slog.Info("loaded install recipes", "path", path, "count", n)
		}
	}
	// Roadmap Phase 77b: where dumps may be uploaded, from the operator's file only.
	if bc, err := backup.LoadConfig(os.Getenv("BACKUP_TARGETS")); err != nil {
		slog.Error("BACKUP_TARGETS is invalid — backups go to a volume claim only", "error", err)
		workloadsHandler.Backup = &backup.Config{}
	} else {
		workloadsHandler.Backup = bc
	}
	workloadsHandler.Catalog = helm.NewCatalog(catalogCfg)
	// Load every repository's index in the background so the first search is quick.
	workloadsHandler.Catalog.Warm()
	workloadsHandler.Releases = &helm.Releases{Catalog: workloadsHandler.Catalog}
	workloadsHandler.InstallJobs = helm.NewJobs()
	origins := originRule(cfg, proxies, auth.Mode)
	provisionStream := stream.ServeProvision(workloadsHandler.Provisions, auth, origins, workloadsHandler.AuditBackground)

	streamHandler := unavailableWSHandler
	logsHandler := unavailableWSHandler
	execHandler := unavailableWSHandler
	nodeTerminalHandler := unavailableWSHandler
	if !registry.Empty() {
		streamHandler = stream.ServeWS(hubRegistry, registry, registry.Default().Name, origins, auth)
		logsHandler = stream.ServeLogs(registry, auth, origins, workloadsHandler.AuditBackground)
		execHandler = stream.ServeExec(registry, auth, origins, workloadsHandler.AuditBackground)
		nodeTerminalHandler = stream.ServeNodeTerminal(registry, auth, origins, workloadsHandler.NodeTerminalGate(), workloadsHandler.AuditBackground)
	}

	// The optional Prometheus endpoint (METRICS_ADDR, Roadmap Phase 117): off unless the operator sets it; always its own
	// listener, never the public one; it reports counts and timings by fixed names and route patterns only.
	ready := newReadiness(readyChecks...)
	var metricsMW func(http.Handler) http.Handler
	var metricsServer *http.Server
	if cfg.MetricsAddr != "" {
		if err := metrics.ValidateAddr(cfg.MetricsAddr, cfg.Port); err != nil {
			slog.Error("invalid metrics address", "error", err)
			os.Exit(1)
		}
		metricsApp := metrics.NewApp(versionFromEnv())
		metricsApp.AddReadiness(func() bool { return ready.evaluate(context.Background()) })
		metricsApp.AddConfigFreshness(workloadsHandler.ConfigFreshness)
		metricsApp.AddLiveUpdates(func() (map[string]uint64, int64) {
			f := stream.Stats()
			return map[string]uint64{"broadcast": f.Broadcast, "queued": f.Queued, "dropped": f.Dropped, "discarded": f.Discarded, "resync": f.Resyncs, "refused": f.Refused, "sent": f.Sent, "send_failed": f.SendFailed}, f.Clients
		})
		if store, ok := auth.Sessions.(authn.ForwardStore); ok && forwardDomain.Enabled() {
			metricsApp.AddForwardGrants(store.Grants)
		}
		workloadsHandler.SetSearchObservers(metricsApp.AddSearch(api.SearchKindNames()))
		safego.SetObserver(metricsApp.AddPanics(safego.Places()))
		metricsApp.AddNodeTerminal(stream.NodeTerminalSlots, provision.TerminalRefusalReasons, stream.GuardReasons)
		workloadsHandler.NodeTerminalRefused, workloadsHandler.NodeTerminalClosed = metricsApp.ObserveTerminalRefusal, metricsApp.ObserveTerminalClosed
		auth.Hooks = authn.Hooks{Login: metricsApp.ObserveLogin, Renewal: metricsApp.ObserveRenewal}
		metricsMW = metricsApp.Middleware
		metricsServer = metrics.NewServer(cfg.MetricsAddr, metricsApp)
	}

	// Optional OpenTelemetry traces (TRACING_ENABLED + OTEL_EXPORTER_OTLP_ENDPOINT, Roadmap Phase 121): off by default.
	tracingMW, tracingShutdown, err := tracing.Setup(ctx, versionFromEnv())
	if err != nil {
		slog.Error("tracing could not be started", "error", err)
		os.Exit(1)
	}
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tracingShutdown(sctx)
	}()

	r := newRouter(routerDeps{
		tracing: tracingMW,
		cfg:     cfg, auth: auth, h: workloadsHandler,
		streamHandler: streamHandler, logsHandler: logsHandler, execHandler: execHandler,
		provisionStream: provisionStream, writeLimiter: writeLimiter,
		nodeTerminalHandler: nodeTerminalHandler,
		ready:               ready, metrics: metricsMW,
	})

	server := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           r,
		ReadHeaderTimeout: 5 * time.Second,
	}

	go func() {
		slog.Info("vinaire backend listening",
			"addr", server.Addr,
			"cors_allowed_origins", cfg.CORSAllowedOrigins,
			"clusters", registry.Names(),
		)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("server error", "error", err)
			stop()
		}
	}()

	if metricsServer != nil {
		go func() {
			slog.Info("metrics listening (GET /metrics, no sign-in: reachable only by the monitoring system)", "addr", metricsServer.Addr)
			if err := metricsServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				slog.Error("metrics server error", "error", err)
				stop()
			}
		}()
	}

	<-ctx.Done()
	slog.Info("shutdown signal received, draining connections")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if metricsServer != nil {
		_ = metricsServer.Shutdown(shutdownCtx)
	}
	if err := server.Shutdown(shutdownCtx); err != nil {
		slog.Error("graceful shutdown failed", "error", err)
		os.Exit(1)
	}
	slog.Info("shutdown complete")
}

// configSyncInterval is how often the saved settings are re-read (CONFIG_SYNC_INTERVAL, a Go duration such as
// "5s"; 1s to 5m; default api.DefaultConfigSyncInterval).
func configSyncInterval() time.Duration {
	raw := os.Getenv("CONFIG_SYNC_INTERVAL")
	if raw == "" {
		return api.DefaultConfigSyncInterval
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < time.Second || d > 5*time.Minute {
		slog.Warn("CONFIG_SYNC_INTERVAL must be a duration between 1s and 5m — using the default", "value", raw, "default", api.DefaultConfigSyncInterval)
		return api.DefaultConfigSyncInterval
	}
	return d
}

// buildClusterRegistry builds one clusters.Entry per configured kubeconfig
// context (Roadmap Phase 11's CLUSTER_CONTEXTS), or a single "default"
// entry from KubeconfigPath/in-cluster config when none are configured —
// preserving pre-Phase-11 single-cluster behavior exactly. A context that
// fails to build a clientset is skipped (logged, non-fatal), same
// resilience pattern as the per-cluster metrics/Gateway API clients below.
//
// It also wires the Registry's lifecycle hook (cluster management via the
// web UI): every cluster — these env-configured ones and any added later,
// live or restored from Store — starts its live-update informers through
// this exact same hook, so there's one code path for "a cluster just
// became known to this Registry," not two.
func buildClusterRegistry(ctx context.Context, cfg config.Config) (*clusters.Registry, *stream.HubRegistry) {
	registry := clusters.NewRegistry()
	hubRegistry := stream.NewHubRegistry()

	registry.SetLifecycleHook(func(e *clusters.Entry) func() {
		hub := stream.NewHub()
		hubRegistry.Set(e.Name, hub)
		clusterCtx, cancel := context.WithCancel(ctx)
		safego.Go(safego.Informers, func() { stream.StartWorkloadInformers(clusterCtx, e, hub) })
		return func() {
			cancel()
			hubRegistry.Delete(e.Name)
		}
	})

	if len(cfg.ClusterContexts) == 0 {
		clientset, restConfig, err := k8s.NewClientset(cfg.KubeconfigPath)
		if err != nil {
			slog.Warn("kubernetes client unavailable", "error", err)
			return registry, hubRegistry
		}
		name := cfg.ClusterName
		if name == "" {
			name = k8s.CurrentContextName(cfg.KubeconfigPath)
		}
		if name == "" {
			name = "default"
		}
		registry.AddDynamic(newClusterEntry(name, clientset, restConfig))
		slog.Info("kubernetes client initialized", "cluster", name)
		return registry, hubRegistry
	}

	for _, name := range cfg.ClusterContexts {
		clientset, restConfig, err := k8s.NewClientsetForContext(cfg.KubeconfigPath, name)
		if err != nil {
			slog.Warn("kubernetes client unavailable for cluster", "cluster", name, "error", err)
			continue
		}
		registry.AddDynamic(newClusterEntry(name, clientset, restConfig))
		slog.Info("kubernetes client initialized", "cluster", name)
	}
	return registry, hubRegistry
}

// buildClusterStore picks where added clusters persist: a Secret when running
// in-cluster, otherwise an encrypted file in VINAIRE_DATA_DIR.
func buildClusterStore(ctx context.Context, cfg config.Config) (clusters.Store, bool) {
	// Roadmap Phase 49: the store's data key can live outside the cluster (Vault Transit).
	// A misconfigured or unreachable provider is fatal: the alternative would be a store
	// on a different key, or unencrypted.
	opts := clusters.StoreOptions{
		EnvKey: cfg.ClusterStoreKey, Previous: cfg.ClusterStorePrevious,
		Rewrap: os.Getenv("KEY_REWRAP_ON_START") == "true",
	}
	prov, err := keyprovider.FromEnv()
	switch {
	case err == nil:
		opts.Provider = prov
		slog.Info("the store key is kept by a key provider", "provider", prov.Name())
	case errors.Is(err, keyprovider.ErrNotConfigured):
	default:
		slog.Error("key provider configuration is invalid", "error", err)
		os.Exit(1)
	}
	open := func() (clusters.Store, bool, error) {
		if s, ok, err := clusters.NewSecretStoreOpts(ctx, opts); err != nil || ok {
			if err != nil {
				return nil, true, err
			}
			return s, true, nil
		}
		if cfg.DataDir == "" {
			return nil, false, nil
		}
		s, err := clusters.NewFileStoreOpts(ctx, cfg.DataDir, opts)
		if err != nil {
			return nil, true, err
		}
		return s, true, nil
	}
	var st clusters.Store
	var ok bool
	for attempt := 1; ; attempt++ {
		st, ok, err = open()
		if err == nil {
			break
		}
		if prov == nil || attempt >= 6 || errors.Is(err, clusters.ErrKeyUnavailable) {
			slog.Error("cluster store: couldn't open it", "error", err)
			if prov != nil || errors.Is(err, clusters.ErrKeyUnavailable) {
				os.Exit(1)
			}
			return nil, false
		}
		slog.Warn("cluster store: waiting for the key provider", "attempt", attempt, "error", err)
		select {
		case <-ctx.Done():
			os.Exit(1)
		case <-time.After(time.Duration(attempt) * 5 * time.Second):
		}
	}
	return st, ok
}

// detectClusterTypes fills in the type of every registered cluster that
// doesn't have one yet (Roadmap Phase 34) — env-configured clusters at
// startup, and any restored from a store written before types existed. It runs
// in the background: detection makes a few API calls per cluster and must not
// delay startup or break one unreachable cluster's neighbours.
func detectClusterTypes(ctx context.Context, registry *clusters.Registry) {
	for _, name := range registry.Names() {
		entry, ok := registry.Get(name)
		if !ok || entry.Type() != clusters.TypeUnknown {
			continue
		}
		entry.SetType(clusters.DetectType(ctx, entry.Clientset, name))
		slog.Info("detected cluster type", "cluster", name, "type", entry.Type())
	}
}

func newClusterEntry(name string, clientset *kubernetes.Clientset, restConfig *rest.Config) *clusters.Entry {
	entry := &clusters.Entry{Name: name, Clientset: clientset, RESTConfig: restConfig}

	if mc, err := metricsclientset.NewForConfig(restConfig); err != nil {
		// Non-fatal: pod CPU/memory usage just degrades to "—" without it.
		slog.Warn("metrics client unavailable", "cluster", name, "error", err)
	} else {
		entry.MetricsClientset = mc
	}

	if gc, err := gatewayclientset.NewForConfig(restConfig); err != nil {
		// Non-fatal: the Network page's Gateway API tab just reports
		// "unavailable" without it. Whether the CRDs themselves are
		// installed is checked per-request (see GatewayRoutes).
		slog.Warn("gateway API client unavailable", "cluster", name, "error", err)
	} else {
		entry.GatewayClientset = gc
	}

	return entry
}

func handleHealthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

// unavailableWSHandler is used in place of a real stream handler when the
// backend booted without a single reachable cluster.
func unavailableWSHandler(w http.ResponseWriter, r *http.Request) {
	http.Error(w, "kubernetes client unavailable", http.StatusServiceUnavailable)
}

// requestLogger logs one structured line per request via slog, replacing
// chi's default text logger.
func requestLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)

		next.ServeHTTP(ww, r)

		attrs := []any{
			"method", r.Method,
			"path", r.URL.Path,
			"status", ww.Status(),
			"bytes", ww.BytesWritten(),
			"duration_ms", time.Since(start).Milliseconds(),
			"request_id", middleware.GetReqID(r.Context()),
		}
		if id := tracing.TraceID(r.Context()); id != "" {
			attrs = append(attrs, "trace_id", id) // ties the log line to a trace
		}
		slog.Info("request", attrs...)
	})
}
