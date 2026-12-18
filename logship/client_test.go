package logship

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/siikanen/gokrazy-azure/imds"
)

// fakeIngest records requests and answers with the given statuses in turn.
func fakeIngest(t *testing.T, statuses []int, retryAfter string, got *[][]Record, auths *[]string) *httptest.Server {
	i := 0
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/dataCollectionRules/dcr-1/streams/Custom-T_CL" ||
			r.URL.Query().Get("api-version") != "2023-01-01" || r.Header.Get("Content-Encoding") != "gzip" ||
			r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("bad request %s %s %v", r.Method, r.URL, r.Header)
		}
		*auths = append(*auths, r.Header.Get("Authorization"))
		zr, _ := gzip.NewReader(r.Body)
		var recs []Record
		json.NewDecoder(zr).Decode(&recs)
		*got = append(*got, recs)
		st := statuses[min(i, len(statuses)-1)]
		i++
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.WriteHeader(st)
	}))
}

func newClient(t *testing.T, ingest *httptest.Server) *Client {
	calls := 0
	meta := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		fmt.Fprintf(w, `{"access_token":"tok%d","expires_on":"%d"}`, calls, time.Now().Add(time.Hour).Unix())
	}))
	t.Cleanup(meta.Close)
	return &Client{Endpoint: ingest.URL, DCR: "dcr-1", Stream: "Custom-T_CL", HTTP: ingest.Client(),
		Tokens: &imds.TokenSource{IMDS: meta.URL, Resource: imds.ResourceMonitor, ClientID: "cid", HTTP: meta.Client(), Now: time.Now}}
}

func TestClient_Sends(t *testing.T) {
	var got [][]Record
	var auths []string
	srv := fakeIngest(t, []int{204}, "", &got, &auths)
	defer srv.Close()
	res := newClient(t, srv).Send(context.Background(), []Record{rec(1)})
	if !res.OK || len(got) != 1 || got[0][0] != rec(1) || auths[0] != "Bearer tok1" {
		t.Errorf("res %+v got %+v auths %q", res, got, auths)
	}
}

func TestClient_401RefetchesToken(t *testing.T) {
	var got [][]Record
	var auths []string
	srv := fakeIngest(t, []int{401, 204}, "", &got, &auths)
	defer srv.Close()
	c := newClient(t, srv)
	first := c.Send(context.Background(), []Record{rec(1)})
	second := c.Send(context.Background(), []Record{rec(1)})
	if first.OK || first.Drop || !second.OK || auths[1] != "Bearer tok2" {
		t.Errorf("first %+v second %+v auths %q", first, second, auths)
	}
}

func TestClient_RetryAfter(t *testing.T) {
	var got [][]Record
	var auths []string
	srv := fakeIngest(t, []int{429}, "7", &got, &auths)
	defer srv.Close()
	if res := newClient(t, srv).Send(context.Background(), []Record{rec(1)}); res.OK || res.Drop || res.RetryAfter != 7*time.Second {
		t.Errorf("res %+v", res)
	}
}

func TestClient_400Drops(t *testing.T) {
	var got [][]Record
	var auths []string
	srv := fakeIngest(t, []int{400}, "", &got, &auths)
	defer srv.Close()
	if res := newClient(t, srv).Send(context.Background(), []Record{rec(1)}); !res.Drop || res.Err == nil {
		t.Errorf("res %+v", res)
	}
}
