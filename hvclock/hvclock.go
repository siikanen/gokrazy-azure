// Package hvclock keeps the system clock on the Azure host's clock.
//
// On Azure the Linux hv_utils driver exposes the host's time as a read-only
// PTP clock named "hyperv". Find locates its device, Clock reads it, and
// Keeper corrects the system clock from it.
package hvclock

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var (
	ErrNoClock     = errors.New("hvclock: no hyperv PTP clock")
	ErrStale       = errors.New("hvclock: the host's last time sample is too old")
	ErrImplausible = errors.New("hvclock: the host clock's time is not plausible")
)

// The host's time is plausible from earliest up to, not including, latest.
// The kernel registers the hyperv clock before the host's first time sample
// arrives; until then the clock reads a date in 2185 with no error.
var (
	earliest = time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	latest   = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
)

// plausible returns t, or an error wrapping ErrImplausible when t is before
// 2025 or in 2100 or later.
func plausible(t time.Time) (time.Time, error) {
	if t.Before(earliest) || !t.Before(latest) {
		return time.Time{}, fmt.Errorf("%w: %s", ErrImplausible, t.UTC().Format(time.RFC3339Nano))
	}
	return t, nil
}

// Plausible returns nil when t is from 2025 up to, not including, 2100, and
// an error wrapping ErrImplausible otherwise.
func Plausible(t time.Time) error {
	_, err := plausible(t)
	return err
}

// Find returns the device ("/dev/ptpN") of the PTP clock whose
// sysRoot/class/ptp/ptpN/clock_name is "hyperv". sysRoot is "/sys".
func Find(sysRoot string) (string, error) {
	names, err := filepath.Glob(filepath.Join(sysRoot, "class", "ptp", "ptp*", "clock_name"))
	if err != nil {
		return "", err
	}
	for _, n := range names {
		b, err := os.ReadFile(n)
		if err != nil {
			continue
		}
		if strings.TrimSpace(string(b)) == "hyperv" {
			return "/dev/" + filepath.Base(filepath.Dir(n)), nil
		}
	}
	return "", ErrNoClock
}

// Clock reads the host's time from an open PTP device.
type Clock struct {
	f *os.File
}

// Open opens the PTP device dev, as returned by Find.
func Open(dev string) (*Clock, error) {
	f, err := os.Open(dev)
	if err != nil {
		return nil, fmt.Errorf("hvclock: %w", err)
	}
	return &Clock{f: f}, nil
}

// FromFile returns a Clock over f, for a descriptor inherited from a parent.
func FromFile(f *os.File) *Clock { return &Clock{f: f} }

// File returns the open device.
func (c *Clock) File() *os.File { return c.f }

// Now returns the host's time. It returns ErrStale when the kernel answers
// ESTALE, which it does when the host's last sample is over 10 minutes old,
// and an error wrapping ErrImplausible when the time is before 2025 or in
// 2100 or later (no sample from the host yet).
func (c *Clock) Now() (time.Time, error) {
	t, err := readPTP(c.f)
	if err != nil {
		return time.Time{}, err
	}
	return plausible(t)
}

// Offset returns host time minus system time. It fails as Now does.
func (c *Clock) Offset() (time.Duration, error) {
	h, err := c.Now()
	if err != nil {
		return 0, err
	}
	return h.Sub(time.Now()), nil
}
