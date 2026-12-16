package x402

// Hardening found by an external x402-conformance client run: a 2xx that is
// really a payment challenge is not a success, and a paid request is never
// redirected with its payment header.

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// paidServer answers an unpaid request with a v2 challenge and hands a paid
// one to `paid`. It records which paths saw a payment header.
type paidServer struct {
	mu       sync.Mutex
	paidHits []string
	srv      *httptest.Server
}

func newPaidServer(t *testing.T, paid http.HandlerFunc) *paidServer {
	t.Helper()
	p := &paidServer{}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if !hasPaymentHeader(r.Header) {
			w.Header().Set("PAYMENT-REQUIRED", b64(map[string]any{
				"x402Version": 2,
				"error":       "Payment required",
				"resource":    map[string]any{"url": "http://" + r.Host + r.URL.Path},
				"accepts":     []map[string]any{offer(nil)},
			}))
			w.WriteHeader(http.StatusPaymentRequired)
			return
		}
		p.mu.Lock()
		p.paidHits = append(p.paidHits, r.URL.Path)
		p.mu.Unlock()
		paid(w, r)
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *paidServer) hits() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.paidHits...)
}

func postTo(c *Client, url string) (*http.Response, error) {
	return c.DoJSON(context.Background(), http.MethodPost, url, map[string]any{"model": "flux", "prompt": "x"}, nil)
}

// A paid request answered 200 with a payment-required body (an x402 offer,
// or a "Payment required" error object) is an error, not a result.
func TestPaid200WithPaymentRequiredBodyIsAnError(t *testing.T) {
	for name, body := range map[string]string{
		"x402 offer":           `{"x402Version":2,"error":"","accepts":[{"scheme":"exact","network":"eip155:8453","amount":"50000"}]}`,
		"v1 offer":             `{"x402Version":1,"accepts":[]}`,
		"error string":         `{"error":"Payment required"}`,
		"error object":         `{"error":{"code":402,"message":"Payment required: send PAYMENT-SIGNATURE"}}`,
		"message, lower case":  `{"message":"payment required"}`,
		"padded, no type hint": "\n  {\"x402Version\": 2, \"accepts\": [] }\n",
	} {
		t.Run(name, func(t *testing.T) {
			p := newPaidServer(t, func(w http.ResponseWriter, r *http.Request) {
				if name != "padded, no type hint" {
					w.Header().Set("Content-Type", "application/json")
				}
				_, _ = w.Write([]byte(body))
			})
			resp, err := postTo(newTestClient(t, 1_000_000), p.srv.URL+"/ondemand/generate")
			if err == nil {
				resp.Body.Close()
				t.Fatalf("a 200 payment-required body came back as a success (status %d)", resp.StatusCode)
			}
			if !strings.Contains(err.Error(), "payment-required body") {
				t.Errorf("err = %v, want a payment-required body error", err)
			}
		})
	}
}

// The unpaid first answer is held to the same rule: a 200 challenge is not a
// free result.
func TestUnpaid200WithOfferBodyIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"x402Version":2,"error":"Payment required","accepts":[]}`))
	}))
	defer srv.Close()
	resp, err := postTo(newTestClient(t, 1_000_000), srv.URL)
	if err == nil {
		resp.Body.Close()
		t.Fatal("a 200 offer came back as a success")
	}
}

// A genuine result whose body mentions the words is still a result, and is
// readable in full after the inspection.
func TestPaid200ResultBodyIsIntact(t *testing.T) {
	want := `{"request_id":"r1","kind":"image","note":"payment required fields: none","x402Version":2}` + strings.Repeat(" ", maxSniffBody)
	p := newPaidServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(want))
	})
	resp, err := postTo(newTestClient(t, 1_000_000), p.srv.URL+"/ondemand/generate")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("body altered: got %d bytes, want %d", len(got), len(want))
	}

	// Small body too, and non-JSON media is left alone.
	for ct, body := range map[string]string{
		"application/json": `{"request_id":"r2","error":null}`,
		"image/png":        `{"x402Version":2,"accepts":[]}`,
	} {
		p := newPaidServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", ct)
			_, _ = w.Write([]byte(body))
		})
		resp, err := postTo(newTestClient(t, 1_000_000), p.srv.URL+"/x")
		if err != nil {
			t.Fatalf("%s: %v", ct, err)
		}
		got, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(got) != body {
			t.Errorf("%s: body %q, want %q", ct, got, body)
		}
	}
}

// A paid request redirected on the same origin (307) is not followed: the
// payment signature is sent once, and the redirect is an error.
func TestPaidRedirectIsNotFollowed(t *testing.T) {
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect, http.StatusFound} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var p *paidServer
			p = newPaidServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/ondemand/generate" {
					http.Redirect(w, r, p.srv.URL+"/ondemand/generate-2", status)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"request_id":"r1"}`))
			})
			for _, v1 := range []bool{false, true} {
				p.mu.Lock()
				p.paidHits = nil
				p.mu.Unlock()
				c := newTestClient(t, 1_000_000)
				var resp *http.Response
				var err error
				if v1 {
					// Same server, but the caller already holds the payment header
					// (v1 spelling): still not replayed.
					req, _ := http.NewRequest(http.MethodGet, p.srv.URL+"/ondemand/generate", nil)
					req.Header.Set("X-PAYMENT", "e30=")
					resp, err = c.Do(req)
				} else {
					resp, err = postTo(c, p.srv.URL+"/ondemand/generate")
				}
				if err == nil {
					resp.Body.Close()
					t.Fatalf("v1=%v: a redirected paid request returned status %d", v1, resp.StatusCode)
				}
				if !strings.Contains(err.Error(), "redirected") {
					t.Errorf("v1=%v: err = %v, want a redirect error", v1, err)
				}
				if got := p.hits(); !eq(got, []string{"/ondemand/generate"}) {
					t.Errorf("v1=%v: payment header seen on %v, want only the original path", v1, got)
				}
			}
		})
	}
}

// Unpaid requests keep normal redirects, and the caller's client is not
// modified.
func TestUnpaidRedirectIsFollowed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hasPaymentHeader(r.Header) {
			t.Error("paid a free route")
		}
		if r.URL.Path == "/old" {
			http.Redirect(w, r, "/new", http.StatusTemporaryRedirect)
			return
		}
		_, _ = w.Write([]byte("ok " + r.URL.Path))
	}))
	defer srv.Close()
	c := newTestClient(t, 0)
	callerHTTP := &http.Client{}
	c.HTTP = callerHTTP
	resp, err := postTo(c, srv.URL+"/old")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(body) != "ok /new" {
		t.Fatalf("status %d body %q, want the redirect followed", resp.StatusCode, body)
	}
	if callerHTTP.CheckRedirect != nil {
		t.Error("the caller's http.Client was modified")
	}
}
