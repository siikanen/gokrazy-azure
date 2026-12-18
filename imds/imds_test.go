package imds

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 15, 10, 0, 0, 123, time.FixedZone("x", 3600))

func fakeIMDS(t *testing.T, calls *int, expiresIn time.Duration, now func() time.Time) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*calls++
		q := r.URL.Query()
		if r.Header.Get("Metadata") != "true" || r.URL.Path != "/metadata/identity/oauth2/token" ||
			q.Get("api-version") != "2018-02-01" || q.Get("resource") != ResourceMonitor || q.Get("client_id") != "cid" {
			t.Errorf("bad token request %s %v", r.URL, r.Header)
		}
		fmt.Fprintf(w, `{"access_token":"tok%d","expires_on":"%d"}`, *calls, now().Add(expiresIn).Unix())
	}))
}

func TestToken_CachesAndRefreshesBeforeExpiry(t *testing.T) {
	now := t0
	clock := func() time.Time { return now }
	calls := 0
	srv := fakeIMDS(t, &calls, time.Hour, clock)
	defer srv.Close()
	ts := &TokenSource{IMDS: srv.URL, Resource: ResourceMonitor, ClientID: "cid", HTTP: srv.Client(), Now: clock}
	a, _ := ts.Token(context.Background())
	b, _ := ts.Token(context.Background())
	now = now.Add(56 * time.Minute) // under 5 minutes left
	c, err := ts.Token(context.Background())
	if err != nil || a != "tok1" || b != "tok1" || c != "tok2" {
		t.Errorf("tokens %q %q %q err %v", a, b, c, err)
	}
}

func TestToken_Invalidate(t *testing.T) {
	calls := 0
	srv := fakeIMDS(t, &calls, time.Hour, func() time.Time { return t0 })
	defer srv.Close()
	ts := &TokenSource{IMDS: srv.URL, Resource: ResourceMonitor, ClientID: "cid", HTTP: srv.Client(), Now: func() time.Time { return t0 }}
	ts.Token(context.Background())
	ts.Invalidate()
	if tok, _ := ts.Token(context.Background()); tok != "tok2" {
		t.Errorf("after Invalidate: %q", tok)
	}
}

func TestToken_ErrorStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":"invalid_request","error_description":"Identity not found"}`, 400)
	}))
	defer srv.Close()
	_, err := (&TokenSource{IMDS: srv.URL, Resource: ResourceMonitor, HTTP: srv.Client(), Now: time.Now}).Token(context.Background())
	if err == nil || !strings.Contains(err.Error(), "400") || !strings.Contains(err.Error(), "Identity not found") {
		t.Errorf("err = %v", err)
	}
}

func TestTokenAsksForTheResource(t *testing.T) {
	var q url.Values
	var meta string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, meta = r.URL.Query(), r.Header.Get("Metadata")
		fmt.Fprintf(w, `{"access_token":"tok","expires_on":"%d"}`, time.Now().Add(time.Hour).Unix())
	}))
	defer srv.Close()
	ts := &TokenSource{IMDS: srv.URL, Resource: ResourceKeyVault, HTTP: srv.Client(), Now: time.Now}
	if _, err := ts.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	if q.Get("resource") != "https://vault.azure.net" || q.Get("api-version") != "2018-02-01" || meta != "true" {
		t.Errorf("query %v, Metadata %q", q, meta)
	}
}

func TestTokenWithoutResourceFails(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls++ }))
	defer srv.Close()
	_, err := (&TokenSource{IMDS: srv.URL, HTTP: srv.Client(), Now: time.Now}).Token(context.Background())
	if err == nil || !strings.Contains(err.Error(), "resource") || calls != 0 {
		t.Errorf("err = %v, requests = %d", err, calls)
	}
}

func TestTokenDefaultsForNilHTTPAndNow(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"access_token":"tok","expires_on":"%d"}`, time.Now().Add(time.Hour).Unix())
	}))
	defer srv.Close()
	ts := &TokenSource{IMDS: srv.URL, Resource: ResourceKeyVault}
	if tok, err := ts.Token(context.Background()); err != nil || tok != "tok" {
		t.Fatalf("tok %q, err %v", tok, err)
	}
	if tok, err := ts.Token(context.Background()); err != nil || tok != "tok" { // from the cache
		t.Fatalf("cached: tok %q, err %v", tok, err)
	}
	if defaultHTTP.Timeout != 10*time.Second {
		t.Errorf("default timeout %v", defaultHTTP.Timeout)
	}
}

// roundTrip answers every request with a token and records its URL.
type roundTrip struct{ url string }

func (rt *roundTrip) RoundTrip(r *http.Request) (*http.Response, error) {
	rt.url = r.URL.String()
	rec := httptest.NewRecorder()
	fmt.Fprintf(rec, `{"access_token":"tok","expires_on":"%d"}`, time.Now().Add(time.Hour).Unix())
	return rec.Result(), nil
}

func TestTokenEmptyIMDSMeansDefaultURL(t *testing.T) {
	rt := &roundTrip{}
	ts := &TokenSource{Resource: ResourceKeyVault, HTTP: &http.Client{Transport: rt}}
	if _, err := ts.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(rt.url, DefaultURL+"/metadata/identity/oauth2/token?") {
		t.Errorf("asked %s", rt.url)
	}
}
