package hvclock

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

type fakeHost struct {
	mu  sync.Mutex
	t   time.Time
	err error
}

func (h *fakeHost) Now() (time.Time, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.t, h.err
}

func (h *fakeHost) setErr(err error) {
	h.mu.Lock()
	h.err = err
	h.mu.Unlock()
}

type fakeSys struct {
	t     time.Time
	sets  []time.Time
	slews []time.Duration
	err   error // returned by Set and Slew
}

func (s *fakeSys) Now() time.Time { return s.t }
func (s *fakeSys) Set(t time.Time) error {
	s.sets = append(s.sets, t)
	return s.err
}
func (s *fakeSys) Slew(d time.Duration) error {
	s.slews = append(s.slews, d)
	return s.err
}

func tick(t *testing.T, delta time.Duration) (*fakeSys, *fakeHost, time.Duration) {
	t.Helper()
	sys := &fakeSys{t: t0}
	host := &fakeHost{t: t0.Add(delta)}
	k := &Keeper{Host: host, Sys: sys}
	off, err := k.Tick()
	if err != nil {
		t.Fatal(err)
	}
	return sys, host, off
}

func TestTickStepsALargeOffset(t *testing.T) {
	sys, host, off := tick(t, 3*time.Second)
	if off != 3*time.Second {
		t.Errorf("offset = %v", off)
	}
	if len(sys.sets) != 1 || !sys.sets[0].Equal(host.t) || len(sys.slews) != 0 {
		t.Errorf("sets=%v slews=%v", sys.sets, sys.slews)
	}
}

func TestTickStepsBackwards(t *testing.T) {
	sys, host, _ := tick(t, -3*time.Second)
	if len(sys.sets) != 1 || !sys.sets[0].Equal(host.t) || len(sys.slews) != 0 {
		t.Errorf("sets=%v slews=%v", sys.sets, sys.slews)
	}
}

func TestTickSlewsASmallOffset(t *testing.T) {
	sys, _, _ := tick(t, 120*time.Millisecond)
	if len(sys.slews) != 1 || sys.slews[0] != 120*time.Millisecond || len(sys.sets) != 0 {
		t.Errorf("sets=%v slews=%v", sys.sets, sys.slews)
	}
}

func TestTickLeavesATinyOffset(t *testing.T) {
	sys, _, _ := tick(t, 200*time.Microsecond)
	if len(sys.slews) != 0 || len(sys.sets) != 0 {
		t.Errorf("sets=%v slews=%v", sys.sets, sys.slews)
	}
}

func TestTickOnStaleHostChangesNothing(t *testing.T) {
	sys := &fakeSys{t: t0}
	k := &Keeper{Host: &fakeHost{err: ErrStale}, Sys: sys}
	if _, err := k.Tick(); !errors.Is(err, ErrStale) {
		t.Fatalf("err = %v, want ErrStale", err)
	}
	if len(sys.slews) != 0 || len(sys.sets) != 0 {
		t.Errorf("sets=%v slews=%v", sys.sets, sys.slews)
	}
}

func TestTickOnImplausibleHostChangesNothing(t *testing.T) {
	sys := &fakeSys{t: t0}
	_, err := plausible(time.Date(2185, 7, 21, 0, 0, 0, 0, time.UTC))
	k := &Keeper{Host: &fakeHost{err: err}, Sys: sys}
	if _, err := k.Tick(); !errors.Is(err, ErrImplausible) {
		t.Fatalf("err = %v, want ErrImplausible", err)
	}
	if len(sys.slews) != 0 || len(sys.sets) != 0 {
		t.Errorf("sets=%v slews=%v", sys.sets, sys.slews)
	}
}

func TestTickNamesTheFailingSystemCall(t *testing.T) {
	boom := errors.New("boom")
	for _, c := range []struct {
		delta time.Duration
		want  string
	}{
		{3 * time.Second, "clock_settime: boom"},
		{100 * time.Millisecond, "adjtimex: boom"},
	} {
		sys := &fakeSys{t: t0, err: boom}
		k := &Keeper{Host: &fakeHost{t: t0.Add(c.delta)}, Sys: sys}
		_, err := k.Tick()
		if err == nil || err.Error() != c.want || !errors.Is(err, boom) {
			t.Errorf("offset %v: err = %v, want %q", c.delta, err, c.want)
		}
	}
}

func TestRunLogsSystemAndHostErrorsApartOncePerMinute(t *testing.T) {
	sys := &fakeSys{t: t0, err: errors.New("boom")}
	host := &fakeHost{t: t0.Add(3 * time.Second)}
	var lines []string
	ticks := make(chan time.Time)
	k := &Keeper{
		Host: host, Sys: sys,
		Log:  func(s string) { lines = append(lines, s) },
		tick: ticks,
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { k.Run(ctx); close(done) }()
	ticks <- t0                      // Set fails: logged
	ticks <- t0.Add(5 * time.Second) // Set fails: within the minute
	host.setErr(ErrStale)
	ticks <- t0.Add(30 * time.Second) // host fails: within the minute
	ticks <- t0.Add(time.Minute)      // host fails: logged
	cancel()
	<-done
	want := []string{"system clock: clock_settime: boom", "host clock: " + ErrStale.Error()}
	if len(lines) != len(want) || lines[0] != want[0] || lines[1] != want[1] {
		t.Fatalf("lines = %q, want %q", lines, want)
	}
}

func TestRunLogsSyncOnceAndErrorsOncePerMinute(t *testing.T) {
	sys := &fakeSys{t: t0}
	host := &fakeHost{t: t0.Add(10 * time.Millisecond)}
	var lines []string
	now := t0
	ticks := make(chan time.Time)
	k := &Keeper{
		Host: host, Sys: sys,
		Log:  func(s string) { lines = append(lines, s) },
		tick: ticks,
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { k.Run(ctx); close(done) }()
	for i := 0; i < 3; i++ {
		ticks <- now
		now = now.Add(5 * time.Second)
	}
	host.setErr(ErrStale)
	for i := 0; i < 5; i++ {
		ticks <- now
		now = now.Add(5 * time.Second)
	}
	cancel()
	<-done
	var synced, errs int
	for _, l := range lines {
		switch {
		case strings.HasPrefix(l, "clock synced to host"):
			synced++
		case strings.HasPrefix(l, "host clock:"):
			errs++
		}
	}
	if synced != 1 || errs != 1 {
		t.Fatalf("synced=%d errs=%d, lines=%q", synced, errs, lines)
	}
}
