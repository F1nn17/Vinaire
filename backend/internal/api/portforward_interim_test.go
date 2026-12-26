package api

// Roadmap Phase 168: a pod's interim (1xx) answers stay in Vinaire. httputil.ReverseProxy sends them on with the pod's
// headers, unfiltered (a Set-Cookie among them), and then clears the response headers, Vinaire's own included.

import (
	"bufio"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/cors"
)

const hintHeaders = "Set-Cookie: vinaire_session=planted\r\nLink: </x.js>; rel=preload\r\n" +
	"Access-Control-Allow-Origin: https://evil.example.com\r\nX-Pod: hint\r\n\r\n"

const interim = "HTTP/1.1 100 Continue\r\n" + hintHeaders + "HTTP/1.1 102 Processing\r\n" + hintHeaders +
	"HTTP/1.1 103 Early Hints\r\n" + hintHeaders + "HTTP/1.1 199 Odd\r\n" + hintHeaders

func TestAPortForwardKeepsThePodsInterimAnswers(t *testing.T) {
	const origin = "https://ui.example.com"
	own := cors.Handler(cors.Options{AllowedOrigins: []string{origin}, AllowCredentials: true, ExposedHeaders: []string{"X-Search-Skipped"}})
	mine := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Vinaire", "yes")
			next.ServeHTTP(w, r)
		})
	}
	for name, c := range map[string]struct {
		asked, answer string
		want          int
	}{
		"a page": {answer: interim + "HTTP/1.1 200 OK\r\nConnection: close\r\nContent-Length: 2\r\n\r\nhi", want: 200},
		"a switch": {asked: wsHeaders, want: 101,
			answer: interim + "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n"},
		"a refused switch": {answer: interim + "HTTP/1.1 101 Switching Protocols\r\n\r\n", want: 502},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newProxyRig(t, own, mine)
			closed := make(chan struct{}, 1)
			rig.hs.api.handle = answeringPod(c.answer, closed)
			conn, br := rig.open(t, "GET", "/x", "Origin: "+origin+"\r\n"+c.asked, "")
			res, err := http.ReadResponse(br, &http.Request{Method: "GET"})
			if err != nil {
				t.Fatal(err)
			}
			if res.StatusCode != c.want {
				t.Fatalf("the first answer is %d %v, want %d", res.StatusCode, res.Header, c.want)
			}
			for header, want := range map[string]string{
				"Access-Control-Allow-Origin":      origin,
				"Access-Control-Allow-Credentials": "true",
				"Access-Control-Expose-Headers":    "X-Search-Skipped",
				"Vary":                             "Origin",
				"X-Vinaire":                        "yes",
			} {
				if got := res.Header.Values(header); len(got) != 1 || got[0] != want {
					t.Errorf("%s: %q, want %q", header, got, want)
				}
			}
			for _, header := range []string{"Set-Cookie", "Link", "X-Pod"} {
				if got := res.Header.Values(header); len(got) != 0 {
					t.Errorf("%s from an interim answer: %q", header, got)
				}
			}
			_ = conn.Close()
			rig.returned(t)
		})
	}
}

// The transport counts the headers of every interim answer against one limit, so a pod cannot send them for ever.
func TestAPortForwardDoesNotFollowInterimAnswersForEver(t *testing.T) {
	const hint = "HTTP/1.1 103 Early Hints\r\nX-Pad: "
	rig := newProxyRig(t)
	res, _ := exchange(t, rig, "GET", "", strings.Repeat(hint+strings.Repeat("p", 4000)+"\r\n\r\n", 3000)+
		"HTTP/1.1 200 OK\r\nConnection: close\r\nContent-Length: 2\r\n\r\nhi")
	if res.StatusCode != http.StatusBadGateway {
		t.Errorf("status %d, want 502", res.StatusCode)
	}
}

// Expect: 100-continue is answered by Vinaire's own server, not by passing the pod's answer on.
func TestAPortForwardUploadExpectingContinue(t *testing.T) {
	for name, c := range map[string]struct {
		takes bool
		want  int
	}{
		"the pod takes it":   {takes: true, want: http.StatusOK},
		"the pod rejects it": {want: http.StatusRequestEntityTooLarge},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newProxyRig(t)
			rig.hs.api.handle = servingPod(func(req *http.Request, br *bufio.Reader, s io.Writer) {
				if !c.takes {
					_, _ = io.WriteString(s, "HTTP/1.1 413 Too Large\r\nConnection: close\r\nContent-Length: 2\r\n\r\nno")
					_, _ = io.Copy(io.Discard, br)
					return
				}
				_, _ = io.WriteString(s, "HTTP/1.1 100 Continue\r\nX-Pod: hint\r\n\r\n")
				body, err := io.ReadAll(req.Body)
				if err != nil {
					return
				}
				_, _ = io.WriteString(s, "HTTP/1.1 200 OK\r\nConnection: close\r\nContent-Length: 5\r\n\r\n"+string(body))
			})
			conn, br := rig.open(t, "POST", "/up", "Expect: 100-continue\r\nContent-Length: 5\r\n", "")
			_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
			res, err := http.ReadResponse(br, &http.Request{Method: "POST"})
			if err == nil && res.StatusCode == http.StatusContinue {
				if len(res.Header) != 0 {
					t.Errorf("100 Continue carries %v", res.Header)
				}
				// A rejecting pod's answer may already be on its way: only the one that takes it needs the body.
				if _, err := io.WriteString(conn, "hello"); err != nil && c.takes {
					t.Fatal(err)
				}
				res, err = http.ReadResponse(br, &http.Request{Method: "POST"})
			} else if c.takes {
				t.Fatalf("no 100 Continue: %v %+v", err, res)
			}
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(res.Body)
			if err != nil || res.StatusCode != c.want || (c.takes && string(body) != "hello") {
				t.Fatalf("status %d %q %v, want %d", res.StatusCode, body, err, c.want)
			}
			_ = conn.Close()
			rig.returned(t)
		})
	}
}
