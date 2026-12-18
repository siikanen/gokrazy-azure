package hvclock

import (
	"errors"
	"testing"

	"golang.org/x/sys/unix"
)

func TestReadErr(t *testing.T) {
	if err := readErr(unix.ESTALE); err != ErrStale {
		t.Errorf("ESTALE: %v, want ErrStale", err)
	}
	err := readErr(unix.EINVAL)
	if errors.Is(err, ErrStale) || !errors.Is(err, unix.EINVAL) {
		t.Errorf("EINVAL: %v", err)
	}
}
