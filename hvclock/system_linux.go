// Supports 64-bit Linux only: unix.Timex.Offset is an int32 on 32-bit.

package hvclock

import (
	"errors"
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// readPTP reads the PTP clock behind f with clock_gettime on the dynamic
// clock id the kernel derives from the descriptor (FD_TO_CLOCKID).
func readPTP(f *os.File) (time.Time, error) {
	clockid := int32((^int(f.Fd()) << 3) | 3)
	var ts unix.Timespec
	if err := unix.ClockGettime(clockid, &ts); err != nil {
		return time.Time{}, readErr(err)
	}
	return time.Unix(ts.Unix()), nil
}

// readErr maps an error of clock_gettime on the PTP clock: ESTALE is
// ErrStale.
func readErr(err error) error {
	if errors.Is(err, unix.ESTALE) {
		return ErrStale
	}
	return fmt.Errorf("hvclock: clock_gettime: %w", err)
}

type realSystemClock struct{}

// RealSystemClock returns the machine's CLOCK_REALTIME. Setting it needs
// CAP_SYS_TIME.
func RealSystemClock() SystemClock { return realSystemClock{} }

func (realSystemClock) Now() time.Time { return time.Now() }

func (realSystemClock) Set(t time.Time) error {
	ts := unix.NsecToTimespec(t.UnixNano())
	return unix.ClockSettime(unix.CLOCK_REALTIME, &ts)
}

func (realSystemClock) Slew(d time.Duration) error {
	tx := unix.Timex{
		Modes:  unix.ADJ_OFFSET_SINGLESHOT,
		Offset: d.Microseconds(),
	}
	_, err := unix.Adjtimex(&tx)
	return err
}
