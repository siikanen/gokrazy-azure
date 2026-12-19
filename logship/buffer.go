package logship

import (
	"encoding/json"
	"fmt"
	"sync"
	"time"
)

// Buffer holds records waiting to be sent, at most maxLines of them. When
// full it drops the oldest and reports how many in the next batch.
type Buffer struct {
	mu       sync.Mutex
	recs     []Record
	max      int
	dropped  int  // dropped since the last Commit that reported them
	reported int  // drop count in the last Batch
	lost     int  // head records dropped since the last Batch
	full     bool // the last Batch was cut by maxBytes
}

func NewBuffer(maxLines int) *Buffer { return &Buffer{max: maxLines} }

// Add appends r, dropping the oldest record when the buffer is full.
func (b *Buffer) Add(r Record) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.recs) >= b.max {
		b.recs = b.recs[1:]
		b.dropped++
		b.lost++
	}
	b.recs = append(b.recs, r)
}

// Batch returns records from the head, up to maxBytes of JSON but always at
// least one, without removing them. A drop report goes first when records
// were dropped.
func (b *Buffer) Batch(maxBytes int, now time.Time) []Record {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []Record
	if b.dropped > 0 {
		out = append(out, Record{TimeGenerated: now.UTC().Format(time.RFC3339Nano), Service: "logship",
			Message: fmt.Sprintf("logship: dropped %d lines", b.dropped)})
	}
	b.reported, b.lost, b.full = b.dropped, 0, false
	size := 1 // "["
	if len(out) > 0 {
		size += jsonSize(out[0]) + 1
	}
	for _, r := range b.recs {
		size += jsonSize(r) + 1 // "," or "]"
		if size > maxBytes && len(out) > 0 {
			b.full = true
			break
		}
		out = append(out, r)
	}
	return out
}

// Commit removes the records of batch, the last value Batch returned, and
// clears the drop count it reported.
func (b *Buffer) Commit(batch []Record) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(batch) - b.lost // head records dropped since Batch are gone already
	if b.reported > 0 {
		n--
	}
	b.recs = b.recs[min(max(n, 0), len(b.recs)):]
	b.dropped -= b.reported
	b.reported, b.lost = 0, 0
}

func (b *Buffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.recs)
}

func jsonSize(r Record) int {
	j, _ := json.Marshal(r) // a struct of strings always marshals
	return len(j)
}
