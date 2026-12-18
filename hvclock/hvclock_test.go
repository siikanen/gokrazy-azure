package hvclock

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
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
