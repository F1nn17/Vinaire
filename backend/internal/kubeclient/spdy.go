package kubeclient

import (
	"net/http"
	"net/url"
	"time"

	streamspdy "k8s.io/streaming/pkg/httpstream/spdy"

	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
	"k8s.io/client-go/transport/spdy"

	"github.com/f1nn17/vinaire/backend/internal/netguard"
)

// Roadmap Phase 163: client-go's SPDY transport (exec, port-forward) never calls rest.Config.Dial — it opens its
// sockets with a *net.Dialer of its own. So the dial guard of a registered cluster (clusters.guardDial) covered
// every list and get, and none of the terminals, `du` runs or port-forwards. These two functions are the only
// way to an upgraded connection to a cluster; a rule test keeps client-go's constructors out of everything else.

// spdyPingPeriod is what client-go's spdy.RoundTripperFor uses.
const spdyPingPeriod = 5 * time.Second

// SPDYRoundTripper is client-go's spdy.RoundTripperFor that keeps the dial guard. A config without Dial (the
// operator's own kubeconfig, in-cluster) gets exactly client-go's. A config with one — only clusters.guardDial
// sets it — gets the same TLS settings, proxy choice and wrappers, with netguard's dialer under them. A function
// can't be put into that transport, only a *net.Dialer, so it is netguard's and not cfg.Dial itself.
func SPDYRoundTripper(cfg *rest.Config) (http.RoundTripper, spdy.Upgrader, error) {
	if cfg.Dial == nil {
		return spdy.RoundTripperFor(cfg)
	}
	tlsConfig, err := rest.TLSConfigFor(cfg)
	if err != nil {
		return nil, nil, err
	}
	proxy := http.ProxyFromEnvironment
	if cfg.Proxy != nil {
		proxy = cfg.Proxy
	}
	upgrade, err := streamspdy.NewRoundTripperWithConfig(streamspdy.RoundTripperConfig{
		TLS:        tlsConfig,
		Proxier:    proxy,
		PingPeriod: spdyPingPeriod,
	})
	if err != nil {
		return nil, nil, err
	}
	// used for the direct connection and for the one to an HTTP or SOCKS5 proxy
	upgrade.Dialer = netguard.Dialer(true)
	wrapper, err := rest.HTTPWrappersForConfig(cfg, upgrade)
	if err != nil {
		return nil, nil, err
	}
	return wrapper, spdy.NewUpgraderForStreaming(upgrade), nil
}

// NewSPDYExecutor is remotecommand.NewSPDYExecutor on SPDYRoundTripper.
func NewSPDYExecutor(cfg *rest.Config, method string, u *url.URL) (remotecommand.Executor, error) {
	wrapper, upgrader, err := SPDYRoundTripper(cfg)
	if err != nil {
		return nil, err
	}
	return remotecommand.NewSPDYExecutorForTransports(wrapper, upgrader, method, u)
}
