package logship

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func fakeIMDS(t *testing.T, calls *int, expiresIn time.Duration, now func() time.Time) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*calls++
		q := r.URL.Query()
		if r.Header.Get("Metadata") != "true" || r.URL.Path != "/metadata/identity/oauth2/token" ||
			q.Get("api-version") != "2018-02-01" || q.Get("resource") != "https://monitor.azure.com" || q.Get("client_id") != "cid" {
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
	ts := &TokenSource{IMDS: srv.URL, ClientID: "cid", HTTP: srv.Client(), Now: clock}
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
	ts := &TokenSource{IMDS: srv.URL, ClientID: "cid", HTTP: srv.Client(), Now: func() time.Time { return t0 }}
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
	_, err := (&TokenSource{IMDS: srv.URL, HTTP: srv.Client(), Now: time.Now}).Token(context.Background())
	if err == nil || !strings.Contains(err.Error(), "400") || !strings.Contains(err.Error(), "Identity not found") {
		t.Errorf("err = %v", err)
	}
}
