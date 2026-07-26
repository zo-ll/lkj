package output

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestHTTPSinkRefusesRedirect(t *testing.T) {
	var landed int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&landed, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer elsewhere.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL, http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()

	err := HTTP{URL: redirector.URL}.Send(context.Background(), "private speech")
	if err == nil {
		t.Fatal("expected the redirect to be refused")
	}
	if n := atomic.LoadInt32(&landed); n != 0 {
		t.Fatalf("transcript was re-sent to the redirect target %d time(s)", n)
	}
}

func TestHTTPSinkOverridesPermissiveClientRedirectPolicy(t *testing.T) {
	var landed int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&landed, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer elsewhere.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL, http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return nil }}
	err := HTTP{URL: redirector.URL, Client: client}.Send(context.Background(), "private speech")
	if err == nil {
		t.Fatal("expected the redirect to be refused")
	}
	if n := atomic.LoadInt32(&landed); n != 0 {
		t.Fatalf("transcript was re-sent to the redirect target %d time(s)", n)
	}
}

func TestCheckHTTPURLRejectsPlaintextToRemoteHost(t *testing.T) {
	if err := CheckHTTPURL("http://example.test/hook", false); err == nil {
		t.Fatal("plaintext to a remote host should be refused")
	}
	if err := CheckHTTPURL("http://example.test/hook", true); err != nil {
		t.Fatalf("explicit opt-in should allow plaintext: %v", err)
	}
}

func TestCheckHTTPURLAllowsLoopbackAndHTTPS(t *testing.T) {
	for _, raw := range []string{
		"http://localhost:8765/input",
		"http://127.0.0.1:8765/input",
		"http://[::1]:8765/input",
		"https://example.test/hook",
	} {
		if err := CheckHTTPURL(raw, false); err != nil {
			t.Errorf("CheckHTTPURL(%q) = %v, want allowed", raw, err)
		}
	}
}

func TestCheckHTTPURLRejectsOtherSchemes(t *testing.T) {
	for _, raw := range []string{"file:///etc/passwd", "ftp://example.test/x", "gopher://example.test"} {
		if err := CheckHTTPURL(raw, true); err == nil {
			t.Errorf("CheckHTTPURL(%q) should be refused", raw)
		}
	}
}

func TestHTTPSinkSendsConfiguredHeaders(t *testing.T) {
	got := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r.Header.Get("authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	sink := HTTP{URL: server.URL, Headers: HTTPHeaders{"Authorization": "Bearer token"}}
	if err := sink.Send(context.Background(), "hello"); err != nil {
		t.Fatal(err)
	}
	if header := <-got; header != "Bearer token" {
		t.Errorf("authorization = %q, want the configured header", header)
	}
}
