package hvclock

import (
	"context"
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
	tick    <-chan time.Time
	wallNow func() time.Time
}

// Tick makes one correction and returns the offset it saw.
func (k *Keeper) Tick() (time.Duration, error) {
	off, _, err := k.correct()
	return off, err
}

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
		return off, true, k.Sys.Set(host)
	case abs >= slewThreshold:
		return off, false, k.Sys.Slew(off)
	}
	return off, false, nil
}

// Run calls Tick every Every until ctx ends, and once at the start.
func (k *Keeper) Run(ctx context.Context) {
	log := k.Log
	if log == nil {
		log = func(string) {}
	}
	wall := k.wallNow
	if wall == nil {
		wall = time.Now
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
	step := func() {
		off, stepped, err := k.correct()
		switch {
		case err != nil:
			if now := wall(); lastErrLog.IsZero() || now.Sub(lastErrLog) >= errLogEvery {
				lastErrLog = now
				log(fmt.Sprintf("host clock: %v", err))
			}
		case !synced:
			synced = true
			log(fmt.Sprintf("clock synced to host (offset %v)", off))
		case stepped:
			log(fmt.Sprintf("clock stepped by %v", off))
		}
	}

	if k.tick == nil {
		step()
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick:
			step()
		}
	}
}
