package logship

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestShipper_RetriesUntilAccepted(t *testing.T) {
	var got [][]Record
	var auths []string
	srv := fakeIngest(t, []int{503, 503, 204}, "", &got, &auths)
	defer srv.Close()
	b := NewBuffer(10)
	b.Add(rec(1))
	ctx, cancel := context.WithCancel(context.Background())
	var slept []time.Duration
	var logs []string
	sleep := func(_ context.Context, d time.Duration) {
		slept = append(slept, d)
		if b.Len() == 0 {
			cancel()
		}
	}
	Ship(ctx, b, newClient(t, srv), 5*time.Second, sleep, func(s string) { logs = append(logs, s) })
	if len(got) != 3 || b.Len() != 0 || !slices.Equal(slept[:2], []time.Duration{time.Second, 2 * time.Second}) {
		t.Errorf("sends %d len %d slept %v", len(got), b.Len(), slept)
	}
	if !slices.Contains(logs, "logship: first batch accepted (1 records)") {
		t.Errorf("logs %q", logs)
	}
}

func TestShipper_LogsErrorsOnceAMinute(t *testing.T) {
	var got [][]Record
	var auths []string
	srv := fakeIngest(t, []int{503}, "", &got, &auths)
	defer srv.Close()
	b := NewBuffer(10)
	b.Add(rec(1))
	ctx, cancel := context.WithCancel(context.Background())
	var slept []time.Duration
	sleep := func(_ context.Context, d time.Duration) {
		if slept = append(slept, d); len(slept) == 8 {
			cancel()
		}
	}
	var logs []string
	Ship(ctx, b, newClient(t, srv), 5*time.Second, sleep, func(s string) { logs = append(logs, s) })
	// Sleeps 1,2,4,8,16,32,60,60 s: logs at 0 s, 63 s and 123 s.
	if len(logs) != 3 || logs[0] != "logship: ingest: 503 Service Unavailable: , retrying in 1s" || b.Len() != 1 {
		t.Errorf("logs %q len %d slept %v", logs, b.Len(), slept)
	}
}

// shipOK runs Ship against a server that accepts everything, calls onSend
// inside each request and onSleep at each sleep, and stops after the 5th sleep
// or 10th send.
func shipOK(t *testing.T, b *Buffer, onSend func()) (sends []int, slept []time.Duration) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		if n++; n >= 10 {
			cancel()
		}
		mu.Unlock()
		onSend()
		w.WriteHeader(204)
	}))
	defer srv.Close()
	sleep := func(_ context.Context, d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		sends, slept = append(sends, n), append(slept, d)
		if len(slept) == 5 {
			cancel()
		}
	}
	Ship(ctx, b, newClient(t, srv), 5*time.Second, sleep, func(string) {})
	return sends, slept
}

func TestShipper_WaitsBetweenBatches(t *testing.T) {
	b := NewBuffer(100)
	b.Add(rec(0))
	i := 0
	sends, slept := shipOK(t, b, func() { i++; b.Add(rec(i)) }) // a line arrives during every send
	if !slices.Equal(sends, []int{1, 2, 3, 4, 5}) || slices.ContainsFunc(slept, func(d time.Duration) bool { return d != 5*time.Second }) {
		t.Errorf("sends before each sleep %v, slept %v", sends, slept)
	}
}

func TestShipper_FullBatchSendsAtOnce(t *testing.T) {
	b := NewBuffer(100)
	for range 20 { // 20 × 32 KiB: two batches
		b.Add(Record{Message: strings.Repeat("x", maxMessage)})
	}
	sends, _ := shipOK(t, b, func() {})
	if sends[0] != 2 || b.Len() != 0 {
		t.Errorf("sends before first sleep %d, left %d", sends[0], b.Len())
	}
}

func TestShipper_DropCommitsAndContinues(t *testing.T) {
	var got [][]Record
	var auths []string
	srv := fakeIngest(t, []int{400, 204}, "", &got, &auths)
	defer srv.Close()
	b := NewBuffer(10)
	b.Add(rec(1))
	ctx, cancel := context.WithCancel(context.Background())
	slept := 0
	sleep := func(context.Context, time.Duration) {
		if slept++; slept == 1 {
			b.Add(rec(2))
		} else {
			cancel()
		}
	}
	var logs []string
	Ship(ctx, b, newClient(t, srv), 5*time.Second, sleep, func(s string) { logs = append(logs, s) })
	if len(got) != 2 || got[0][0] != rec(1) || got[1][0] != rec(2) || b.Len() != 0 ||
		len(logs) == 0 || !strings.HasSuffix(logs[0], ", dropped 1 records") {
		t.Errorf("got %v len %d logs %q", got, b.Len(), logs)
	}
}

func TestShipper_NoErrorLogOnShutdown(t *testing.T) {
	var got [][]Record
	var auths []string
	ctx, cancel := context.WithCancel(context.Background())
	srv := fakeIngest(t, []int{503}, "", &got, &auths)
	defer srv.Close()
	c := newClient(t, srv)
	tr := c.HTTP.Transport
	c.HTTP = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		cancel() // shutdown arrives while the request is out
		return tr.RoundTrip(r)
	})}
	b := NewBuffer(10)
	b.Add(rec(1))
	var logs []string
	Ship(ctx, b, c, 5*time.Second, func(context.Context, time.Duration) { t.Error("slept") }, func(s string) { logs = append(logs, s) })
	if len(logs) != 0 || b.Len() != 1 {
		t.Errorf("logs %q len %d", logs, b.Len())
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
