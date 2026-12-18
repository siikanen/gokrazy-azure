package hvclock

import (
	"context"
	"errors"
	"fmt"
	"time"
)

const (
	stepThreshold = 500 * time.Millisecond // at or above: step
	slewThreshold = time.Millisecond       // at or above: slew; below: leave
	errLogEvery   = time.Minute
)

// HostClock is the host's time.
type HostClock interface{ Now() (time.Time, error) }

// SystemClock is the clock to correct.
type SystemClock interface {
	Now() time.Time
	Set(time.Time) error      // step
	Slew(time.Duration) error // gradual correction
}

// Keeper corrects Sys from Host.
type Keeper struct {
	Host  HostClock
	Sys   SystemClock
	Every time.Duration // 0 means 5 s
	Log   func(string)

	// Set by tests.
	tick <-chan time.Time
}

// Tick makes one correction and returns the offset it saw. A failure of
// Sys.Set is returned as "clock_settime: <err>", of Sys.Slew as
// "adjtimex: <err>".
func (k *Keeper) Tick() (time.Duration, error) {
	off, _, err := k.correct()
	return off, err
}

// sysError is a failure to correct the system clock, as opposed to a
// failure to read the host's.
type sysError struct{ error }

func (e sysError) Unwrap() error { return e.error }

// correct reports the offset and whether it stepped the clock.
func (k *Keeper) correct() (off time.Duration, stepped bool, err error) {
	host, err := k.Host.Now()
	if err != nil {
		return 0, false, err
	}
	off = host.Sub(k.Sys.Now())
	abs := off
	if abs < 0 {
		abs = -abs
	}
	switch {
	case abs >= stepThreshold:
		if err := k.Sys.Set(host); err != nil {
			return off, true, sysError{fmt.Errorf("clock_settime: %w", err)}
		}
		return off, true, nil
	case abs >= slewThreshold:
		if err := k.Sys.Slew(off); err != nil {
			return off, false, sysError{fmt.Errorf("adjtimex: %w", err)}
		}
		return off, false, nil
	}
	return off, false, nil
}

// Run calls Tick every Every until ctx ends, and once at the start. It logs
// "host clock: <err>" when the host's clock cannot be read and
// "system clock: <err>" when the system clock cannot be corrected, together
// at most once a minute.
func (k *Keeper) Run(ctx context.Context) {
	log := k.Log
	if log == nil {
		log = func(string) {}
	}
	tick := k.tick
	if tick == nil {
		every := k.Every
		if every == 0 {
			every = 5 * time.Second
		}
		t := time.NewTicker(every)
		defer t.Stop()
		tick = t.C
	}

	synced := false
	var lastErrLog time.Time
	step := func(now time.Time) {
		off, stepped, err := k.correct()
		switch {
		case err != nil:
			if lastErrLog.IsZero() || now.Sub(lastErrLog) >= errLogEvery {
				lastErrLog = now
				which := "host clock"
				if errors.As(err, new(sysError)) {
					which = "system clock"
				}
				log(fmt.Sprintf("%s: %v", which, err))
			}
		case !synced:
			synced = true
			log(fmt.Sprintf("clock synced to host (offset %v)", off))
		case stepped:
			log(fmt.Sprintf("clock stepped by %v", off))
		}
	}

	if k.tick == nil {
		step(time.Now())
	}
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick:
			step(now)
		}
	}
}
