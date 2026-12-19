package logship

import (
	"strconv"
	"strings"
	"testing"
)

func rec(i int) Record { return Record{Service: "s", Message: strconv.Itoa(i)} }

func TestBuffer_DropsOldestAndReportsCount(t *testing.T) {
	b := NewBuffer(3)
	for i := range 5 {
		b.Add(rec(i))
	}
	got := b.Batch(1<<20, t0)
	if len(got) != 4 || got[0].Message != "logship: dropped 2 lines" || got[0].Service != "logship" ||
		got[1].Message != "2" || got[3].Message != "4" {
		t.Fatalf("batch %+v", got)
	}
	b.Commit(got)
	if b.Len() != 0 || len(b.Batch(1<<20, t0)) != 0 {
		t.Errorf("after commit: len %d", b.Len())
	}
}

func TestBuffer_BatchBySize(t *testing.T) {
	b := NewBuffer(100)
	for i := range 10 {
		b.Add(Record{Message: strings.Repeat("x", 100) + strconv.Itoa(i)})
	}
	got := b.Batch(350, t0)
	if len(got) != 2 {
		t.Errorf("batch of %d records, want 2 within 350 bytes of JSON", len(got))
	}
	if one := NewBuffer(1); true {
		one.Add(Record{Message: strings.Repeat("x", 1000)})
		if len(one.Batch(10, t0)) != 1 {
			t.Error("an oversized single record must still be returned")
		}
	}
}

func TestBuffer_UncommittedBatchStays(t *testing.T) {
	b := NewBuffer(10)
	b.Add(rec(1))
	b.Batch(1<<20, t0)
	if got := b.Batch(1<<20, t0); len(got) != 1 || got[0].Message != "1" {
		t.Errorf("second Batch without Commit: %+v", got)
	}
}

func TestBuffer_CommitKeepsLaterRecords(t *testing.T) {
	b := NewBuffer(3)
	b.Add(rec(0))
	b.Add(rec(1))
	got := b.Batch(1<<20, t0) // 0, 1
	b.Add(rec(2))
	b.Add(rec(3)) // drops 0, which was in the batch
	b.Commit(got)
	if b.Len() != 2 {
		t.Fatalf("len %d after commit, want 2", b.Len())
	}
	next := b.Batch(1<<20, t0)
	if len(next) != 3 || next[0].Message != "logship: dropped 1 lines" || next[1].Message != "2" {
		t.Errorf("next batch %+v", next)
	}
}
