package hvclock

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeClock(t *testing.T, root, ptp, name string) {
	t.Helper()
	dir := filepath.Join(root, "class", "ptp", ptp)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "clock_name"), []byte(name), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFindPicksHypervByName(t *testing.T) {
	root := t.TempDir()
	writeClock(t, root, "ptp0", "mlx5_ptp\n")
	writeClock(t, root, "ptp1", "hyperv\n")
	got, err := Find(root)
	if err != nil {
		t.Fatal(err)
	}
	if got != "/dev/ptp1" {
		t.Fatalf("Find = %q, want /dev/ptp1", got)
	}
}

func TestFindWithoutHyperv(t *testing.T) {
	root := t.TempDir()
	if _, err := Find(root); !errors.Is(err, ErrNoClock) {
		t.Fatalf("empty tree: err = %v, want ErrNoClock", err)
	}
	writeClock(t, root, "ptp0", "KVM virtual PTP\n")
	if _, err := Find(root); !errors.Is(err, ErrNoClock) {
		t.Fatalf("kvm only: err = %v, want ErrNoClock", err)
	}
}

func TestPlausible(t *testing.T) {
	lo := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	hi := time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		t  time.Time
		ok bool
	}{
		{lo.Add(-time.Nanosecond), false},
		{lo, true},
		{hi.Add(-time.Nanosecond), true},
		{hi, false},
		{time.Date(2185, 7, 21, 23, 34, 33, 0, time.UTC), false}, // as read before the host's first sample
		{time.Unix(0, 0), false},
	} {
		got, err := plausible(c.t)
		switch {
		case c.ok && (err != nil || !got.Equal(c.t)):
			t.Errorf("plausible(%v) = %v, %v; want it back", c.t, got, err)
		case !c.ok && !errors.Is(err, ErrImplausible):
			t.Errorf("plausible(%v): err = %v, want ErrImplausible", c.t, err)
		}
	}
}

func TestPlausibleExported(t *testing.T) {
	for _, c := range []struct {
		t  time.Time
		ok bool
	}{
		{time.Date(2024, 12, 31, 23, 59, 59, 0, time.UTC), false},
		{time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC), true},
		{time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC), false},
	} {
		err := Plausible(c.t)
		switch {
		case c.ok && err != nil:
			t.Errorf("Plausible(%v) = %v, want nil", c.t, err)
		case !c.ok && !errors.Is(err, ErrImplausible):
			t.Errorf("Plausible(%v) = %v, want ErrImplausible", c.t, err)
		}
	}
}
