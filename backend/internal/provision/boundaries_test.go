package provision

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// The edges of the checks that stand between a request and a machine: each case here is one side of a limit or one
// half of a condition that no other test held.

func TestTargetLimits(t *testing.T) {
	// a cancelled context makes a name lookup fail at once, so the name cases need no network
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	label := strings.Repeat("a", 62) + "."
	longest := strings.Repeat(label, 4) + "a" // 4*63+1 = 253
	for _, c := range []struct {
		what, host string
		port       int
		want       string // "" = accepted
	}{
		{"lowest port", "192.0.2.10", 1, ""},
		{"highest port", "192.0.2.10", 65535, ""},
		{"port zero", "192.0.2.10", 0, "port must be"},
		{"port too high", "192.0.2.10", 65536, "port must be"},
		{"a host that is no host", "bad host", 22, "host must be"},
		{"the longest name", longest, 22, "couldn't resolve"},
		{"a name one too long", longest + "a", 22, "host must be"},
	} {
		ip, err := ValidateTarget(ctx, c.host, c.port, "root")
		switch {
		case c.want == "" && (err != nil || ip != c.host):
			t.Errorf("%s: %q, %v", c.what, ip, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: %v, want %q", c.what, err, c.want)
		}
	}
	// a name is resolved and what it resolves to is checked
	if ip, err := ValidateTarget(context.Background(), "localhost", 22, "root"); err == nil || !strings.Contains(err.Error(), "isn't allowed") {
		t.Errorf("a name for this machine was accepted: %q, %v", ip, err)
	}
}

func TestVersionIsOptionalButShaped(t *testing.T) {
	for v, ok := range map[string]bool{"": true, "v1.35.5+k3s1": true, "latest; reboot": false} {
		if err := ValidateVersion(v); (err == nil) != ok {
			t.Errorf("%q: %v", v, err)
		}
	}
}

func TestFailureReasonNamesOnlyWhatItIs(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{errors.New("something else"), "other"},
		{netErr{timeout: false}, "other"},
		{netErr{timeout: true}, "timeout"},
		{nil, "other"},
	} {
		if got := FailureReason(c.err); got != c.want {
			t.Errorf("%v: %q, want %q", c.err, got, c.want)
		}
	}
}

type netErr struct{ timeout bool }

func (netErr) Error() string   { return "net" }
func (e netErr) Timeout() bool { return e.timeout }
func (netErr) Temporary() bool { return false }

func TestTheLastLineWithoutANewlineIsNotLost(t *testing.T) {
	var got []string
	w := &lineWriter{onLine: func(s string) { got = append(got, s) }}
	_, _ = w.Write([]byte("one\ntwo"))
	w.flush()
	w.flush()
	if !slices.Equal(got, []string{"one", "two"}) {
		t.Errorf("lines: %q", got)
	}
}

// The shortest secret that is scrubbed is four characters; a line of a key, eight.
func TestShortestScrubbedSecrets(t *testing.T) {
	r := NewRedactor("abcd", "-----\n12345678\n1234567")
	for in, want := range map[string]string{
		"x abcd y":   "x " + redacted + " y",
		"x 12345678": "x " + redacted,
		"x 1234567":  "x 1234567",
	} {
		if got := r.Redact(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestClusterCollisionsAndClock(t *testing.T) {
	existing := []NodeIdentity{{Name: "n1", SystemUUID: "aaaa"}}
	for _, c := range []struct {
		what  string
		facts NodeFacts
		ok    bool
	}{
		{"another machine", NodeFacts{Hostname: "n2", ProductUUID: "bbbb"}, true},
		{"a clone", NodeFacts{Hostname: "n2", ProductUUID: "AAAA"}, false},
		{"a clock that was not read", NodeFacts{Hostname: "n2"}, true},
		{"a clock a minute off", NodeFacts{Hostname: "n2", Epoch: time.Now().Add(time.Minute).Unix()}, true},
		{"a clock an hour off", NodeFacts{Hostname: "n2", Epoch: time.Now().Add(time.Hour).Unix()}, false},
	} {
		if err := checkAgainstCluster(context.Background(), c.facts, existing, func(string) {}); (err == nil) != c.ok {
			t.Errorf("%s: %v", c.what, err)
		}
	}
}

// Installing and joining take minutes: none of these limits may shrink to nothing.
func TestTimeLimitsLeaveRoomForTheWork(t *testing.T) {
	if runTimeout < 10*time.Minute {
		t.Errorf("a run gets %s", runTimeout)
	}
	if dialTimeout < 5*time.Second {
		t.Errorf("connecting gets %s", dialTimeout)
	}
}

func TestAFinishedRunCanStillBeReadAfterTheNextStarts(t *testing.T) {
	r := NewRegistry()
	first, err := r.New("alice", "k3s", "h")
	if err != nil {
		t.Fatal(err)
	}
	first.finish(StatusFailed, "no", "")
	if _, err := r.New("alice", "k3s", "h"); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.Get(first.ID, "alice"); !ok {
		t.Error("the finished run is already gone")
	}
}

func TestK3sScriptsSetOnlyWhatWasAsked(t *testing.T) {
	has := func(script, name string) bool { return strings.Contains(script, "export "+name+"=") }
	if has(installControlPlaneScript(ControlPlaneOptions{TLSSAN: "h"}), "INSTALL_K3S_VERSION") {
		t.Error("an empty version was exported")
	}
	if !has(installControlPlaneScript(ControlPlaneOptions{TLSSAN: "h", Version: "v1.35.5+k3s1"}), "INSTALL_K3S_VERSION") {
		t.Error("the version was not exported")
	}
	bare := joinScript(JoinInfo{ServerURL: "https://h:6443", Token: "t"})
	full := joinScript(JoinInfo{ServerURL: "https://h:6443", Token: "t", Version: "v1.35.5+k3s1", NodeName: "n"})
	for _, name := range []string{"INSTALL_K3S_VERSION", "K3S_NODE_NAME"} {
		if has(bare, name) || !has(full, name) {
			t.Errorf("%s: bare %v, full %v", name, has(bare, name), has(full, name))
		}
	}
}

func TestK3sNeedsAnAddressToJoin(t *testing.T) {
	if got, err := (K3s{}).JoinEndpoint("https://h:6443", ""); err != nil || got != "https://h:6443" {
		t.Errorf("%q, %v", got, err)
	}
	if _, err := (K3s{}).JoinEndpoint("", ""); err == nil || !strings.Contains(err.Error(), "required") {
		t.Errorf("no address: %v", err)
	}
}

func TestKubeadmTakesAnIPv6CertificateAddressAndTenIgnoredChecks(t *testing.T) {
	k := Kubeadm{Config: DefaultKubeadmConfig()}
	opts, err := NormalizeKubeadmOptions(k.Config, KubeadmOptions{IgnorePreflightErrors: slices.Repeat([]string{"Swap"}, 10)})
	if err != nil {
		t.Fatalf("ten ignored checks: %v", err)
	}
	if _, err := NormalizeKubeadmOptions(k.Config, KubeadmOptions{IgnorePreflightErrors: slices.Repeat([]string{"Swap"}, 11)}); err == nil {
		t.Error("eleven ignored checks were accepted")
	}
	f := &fakeRunner{}
	if err := k.InstallControlPlane(context.Background(), f, ControlPlaneOptions{TLSSAN: "2001:db8::1", Kubeadm: opts}, func(string) {}); err != nil {
		t.Errorf("an IPv6 address: %v", err)
	}
}

func TestKubeadmConfigNeedsBothLists(t *testing.T) {
	full := DefaultKubeadmConfig()
	for what, c := range map[string]KubeadmConfig{"no versions": {CNIs: full.CNIs}, "no pod networks": {Versions: full.Versions}} {
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "at least one version and one CNI") {
			t.Errorf("%s: %v", what, err)
		}
	}
}

func TestARunKeepsItsLatestEventsAndBelongsToWhoStartedIt(t *testing.T) {
	r := NewRegistry()
	j, err := r.New("alice", "k3s", "h")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := r.Get(j.ID, "bob"); ok {
		t.Error("another person can read the run")
	}
	for range maxEvents + 5 {
		j.Log("line")
	}
	replay, _, stop := j.Subscribe(-1)
	stop()
	if len(replay) != maxEvents || replay[0].Seq != 5 || replay[len(replay)-1].Seq != maxEvents+4 {
		t.Errorf("%d events, %d..%d", len(replay), replay[0].Seq, replay[len(replay)-1].Seq)
	}
	// as many runs at once as allowed, then no more until one ends
	for range maxRunningJobs - 1 {
		if _, err := r.New("alice", "k3s", "h"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.New("alice", "k3s", "h"); !errors.Is(err, ErrTooManyJobs) {
		t.Errorf("one run too many: %v", err)
	}
	j.finish(StatusSucceeded, "", "n1")
	if _, err := r.New("alice", "k3s", "h"); err != nil {
		t.Errorf("after one ended: %v", err)
	}
}
