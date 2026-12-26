package forwardhost

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func domain(t testing.TB, s string) Domain {
	t.Helper()
	d, err := Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

var label = Label([]byte("key"), "a", "b")

func TestParse(t *testing.T) {
	if d := domain(t, ""); d.Enabled() {
		t.Error("empty is off")
	}
	if got := domain(t, "ports.example.com:443").String(); got != "ports.example.com" {
		t.Errorf(":443 is implied, got %q", got)
	}
	if got := domain(t, "ports.example.com:8443").Origin(label); got != "https://"+label+".ports.example.com:8443" {
		t.Errorf("origin: %q", got)
	}
	for _, s := range []string{"example", "*.ports.example.com", "https://ports.example.com", "ports.example.com/x", "Ports.Example.com",
		"10.0.0.1", "ports..example.com", "-a.example.com", "ports.example.com:0", "ports.example.com:x", "ports.example.com.",
		"a b.example.com", strings.Repeat("a.", 120) + "com"} {
		if _, err := Parse(s); err == nil {
			t.Errorf("Parse(%q) was accepted", s)
		}
	}
}

func TestClassify(t *testing.T) {
	d := domain(t, "ports.example.com")
	for host, want := range map[string]struct {
		apps  bool
		label string
	}{
		label + ".ports.example.com":                  {true, label},
		strings.ToUpper(label) + ".PORTS.example.com": {true, label},
		label + ".ports.example.com:8443":             {true, label},
		label + ".ports.example.com.":                 {true, ""},
		label + ".ports.example.com:1:2":              {true, ""},
		"x." + label + ".ports.example.com":           {true, ""},
		"vinaire.ports.example.com":                   {true, ""},
		"a@" + label + ".ports.example.com":           {true, ""},
		"ports.example.com":                           {false, ""},
		"vinaire.example.com":                         {false, ""},
		label + ".ports.example.com.evil.test":        {false, ""},
		label + "ports.example.com":                   {false, ""},
		"10.42.0.7:8080":                              {false, ""},
		"[::1]:8080":                                  {false, ""},
		"":                                            {false, ""},
	} {
		apps, l := d.Classify(host)
		if apps != want.apps || l != want.label {
			t.Errorf("Classify(%q) = %v %q, want %v %q", host, apps, l, want.apps, want.label)
		}
	}
	if apps, _ := (Domain{}).Classify(label + ".ports.example.com"); apps {
		t.Error("nothing is an app's host when the feature is off")
	}
}

// Never: a name under the domain treated as Vinaire's own, or a label for a Host that is not exactly that label's.
func FuzzClassify(f *testing.F) {
	d := Domain{name: "ports.example.com"}
	for _, s := range []string{label + ".ports.example.com", "a.ports.example.com:80", "ports.example.com", "x.PORTS.EXAMPLE.COM.", "[::1]:1", "a:b:c",
		"\u212a.ports.example.com", label + ".ports.example.com@evil"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, host string) {
		apps, l := d.Classify(host)
		name, _, _ := strings.Cut(asciiLower(host), ":")
		if strings.HasSuffix(strings.TrimRight(name, ". "), ".ports.example.com") && !apps {
			t.Fatalf("%q is under the domain and would reach Vinaire", host)
		}
		if l != "" && (!apps || name != l+".ports.example.com" || !hostLabelRe.MatchString(l)) {
			t.Fatalf("Classify(%q) gave the label %q", host, l)
		}
	})
}

func TestLabelIsOpaqueAndStable(t *testing.T) {
	a := Label([]byte("key"), "prod", "payments", "db-0")
	if !hostLabelRe.MatchString(a) || a != Label([]byte("key"), "prod", "payments", "db-0") {
		t.Fatalf("label %q", a)
	}
	if strings.Contains(a, "prod") || a == Label([]byte("other"), "prod", "payments", "db-0") || a == Label([]byte("key"), "prodpayments", "", "db-0") {
		t.Error("a label depends on the key and on where one part ends")
	}
}

func TestRequestAllowed(t *testing.T) {
	const own = "https://a.ports.example.com"
	for name, c := range map[string]struct {
		method, site, mode, dest, origin, upgrade string
		want                                      bool
	}{
		"the app's own fetch":            {"POST", "same-origin", "cors", "empty", own, "", true},
		"the app's own post, origin off": {"POST", "same-origin", "navigate", "document", "null", "", true},
		"a tool":                         {"POST", "", "", "", "", "", true},
		"the app's websocket, no sfs":    {"GET", "", "", "", own, "websocket", true},
		"a sibling's websocket, no sfs":  {"GET", "", "", "", "https://b.ports.example.com", "websocket", false},
		"a sibling's websocket":          {"GET", "same-site", "websocket", "empty", "https://b.ports.example.com", "websocket", false},
		"a sibling's form":               {"POST", "same-site", "navigate", "document", "null", "", false},
		"a sibling's script":             {"GET", "same-site", "no-cors", "script", "", "", false},
		"a sibling's frame":              {"GET", "same-site", "navigate", "iframe", "", "", false},
		"a link to the app":              {"GET", "cross-site", "navigate", "document", "", "", true},
		"a sandboxed frame":              {"POST", "cross-site", "cors", "empty", "null", "", false},
		"typed":                          {"GET", "none", "navigate", "document", "", "", true},
		"another origin, no sfs":         {"POST", "", "", "", "https://evil.test", "", false},
		"null, no sfs":                   {"POST", "", "", "", "null", "", false},
	} {
		r := httptest.NewRequest(c.method, "/", nil)
		for k, v := range map[string]string{"Sec-Fetch-Site": c.site, "Sec-Fetch-Mode": c.mode, "Sec-Fetch-Dest": c.dest, "Origin": c.origin, "Upgrade": c.upgrade} {
			if v != "" {
				r.Header.Set(k, v)
			}
		}
		if got := RequestAllowed(r, own); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

func TestCookies(t *testing.T) {
	for in, want := range map[string]string{
		"sid=1; Path=/; HttpOnly":                  "sid=1; Path=/; HttpOnly",
		"sid=1; Domain=example.com; Secure":        "sid=1; Secure",
		"sid=1;DOMAIN = .ports.example.com":        "sid=1",
		"__Host-app=1; Path=/; Secure":             "__Host-app=1; Path=/; Secure",
		"vinaire_session=x":                        "",
		"__Host-vinaire_session=x; Path=/; Secure": "",
		"__Host-vinaire_forward=x":                 "",
		"__SECURE-Vinaire_oidc_pending=x":          "",
		" vinaire_theme =x":                        "",
		"=__Host-vinaire_session=evil":             "",
		"__Host-vinaire_session":                   "",
		"sid=1\r\nSet-Cookie: a=b":                 "",
	} {
		got, ok := FilterSetCookie(in)
		if ok != (want != "") || got != want {
			t.Errorf("FilterSetCookie(%q) = %q %v, want %q", in, got, ok, want)
		}
	}
	got := FilterCookieHeader([]string{CookieName + "=secret; a=1; vinaire_session=s", "__Host-vinaire_session=t; b=2; nameless"})
	if got != "a=1; b=2" {
		t.Errorf("the pod gets %q", got)
	}
}

// Never: a Domain attribute, or one of Vinaire's names, left in a cookie that passes.
func FuzzFilterSetCookie(f *testing.F) {
	for _, s := range []string{"a=b; Domain=x", "vinaire_session=1", "__Host-__Secure-vinaire=1", "=x", "a=b;;domain;Domain=", "a=vinaire"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, line string) {
		out, ok := FilterSetCookie(line)
		if !ok {
			return
		}
		parts := strings.Split(out, ";")
		name, _, _ := strings.Cut(parts[0], "=")
		if strings.TrimSpace(name) == "" || reservedCookie(name) {
			t.Fatalf("%q passed with the name %q", line, name)
		}
		for _, p := range parts[1:] {
			attr, _, _ := strings.Cut(p, "=")
			if asciiLower(strings.TrimSpace(attr)) == "domain" {
				t.Fatalf("%q kept a Domain: %q", line, out)
			}
		}
	})
}
