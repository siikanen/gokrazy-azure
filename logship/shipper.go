package logship

import (
	"context"
	"fmt"
	"time"
)

// Ship sends batches from b until ctx ends. sleep must return early when ctx
// ends. Error lines go to log at most once a minute of sleep time, because
// they come back into b through syslog.
func Ship(ctx context.Context, b *Buffer, c *Client, every time.Duration, sleep func(context.Context, time.Duration), log func(string)) {
	backoff := time.Second
	var clock, lastLog time.Duration // clock: total time passed to sleep
	logged, accepted := false, false
	logErr := func(s string) {
		if !logged || clock-lastLog >= time.Minute {
			log(s)
			logged, lastLog = true, clock
		}
	}
	for ctx.Err() == nil {
		batch := b.Batch(512<<10, time.Now())
		full := b.full // only Batch writes it, and only this goroutine calls Batch
		if len(batch) == 0 {
			sleep(ctx, every)
			clock += every
			continue
		}
		res := c.Send(ctx, batch)
		if !res.OK && !res.Drop {
			if ctx.Err() != nil {
				return // shutting down, not a send failure
			}
			wait := max(backoff, res.RetryAfter)
			backoff = min(backoff*2, time.Minute)
			logErr(fmt.Sprintf("logship: %v, retrying in %ds", res.Err, int(wait/time.Second)))
			sleep(ctx, wait)
			clock += wait
			continue
		}
		b.Commit(batch)
		if res.OK {
			backoff = time.Second
			if !accepted {
				accepted = true
				log(fmt.Sprintf("logship: first batch accepted (%d records)", len(batch)))
			}
		} else {
			logErr(fmt.Sprintf("logship: %v, dropped %d records", res.Err, len(batch)))
		}
		if !full { // a full batch means more is waiting: send it at once
			sleep(ctx, every)
			clock += every
		}
	}
}
