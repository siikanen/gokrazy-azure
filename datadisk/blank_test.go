package datadisk

import (
	"os"
	"path/filepath"
	"testing"
)

// image writes a size-byte file with the given bytes set, and returns its path.
func image(t *testing.T, size int, set map[int]byte) string {
	t.Helper()
	b := make([]byte, size)
	for off, v := range set {
		b[off] = v
	}
	p := filepath.Join(t.TempDir(), "disk.img")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestIsBlank_Zeros(t *testing.T) {
	blank, err := IsBlank(image(t, 2<<20, nil))
	if err != nil || !blank {
		t.Fatalf("IsBlank = %v, %v; want true", blank, err)
	}
}

func TestIsBlank_PartitionTable(t *testing.T) {
	blank, err := IsBlank(image(t, 2<<20, map[int]byte{510: 0x55, 511: 0xAA}))
	if err != nil || blank {
		t.Fatalf("IsBlank = %v, %v; want false", blank, err)
	}
}

func TestIsBlank_DataLateInFirstMiB(t *testing.T) {
	blank, err := IsBlank(image(t, 2<<20, map[int]byte{1<<20 - 1: 1}))
	if err != nil || blank {
		t.Fatalf("IsBlank = %v, %v; want false", blank, err)
	}
}

func TestIsBlank_ShortDeviceIsError(t *testing.T) {
	if blank, err := IsBlank(image(t, 4096, nil)); err == nil || blank {
		t.Fatalf("IsBlank = %v, %v; want false and an error", blank, err)
	}
}

func TestHasExt4(t *testing.T) {
	ok, err := HasExt4(image(t, 2<<20, map[int]byte{1080: 0x53, 1081: 0xEF}))
	if err != nil || !ok {
		t.Fatalf("HasExt4(ext4) = %v, %v; want true", ok, err)
	}
	ok, err = HasExt4(image(t, 2<<20, nil))
	if err != nil || ok {
		t.Fatalf("HasExt4(zeros) = %v, %v; want false", ok, err)
	}
}

func TestFormat_RefusesNonBlank(t *testing.T) {
	dir := t.TempDir()
	ran := filepath.Join(dir, "ran")
	stub := filepath.Join(dir, "mke2fs")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\ntouch "+ran+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Format(image(t, 2<<20, map[int]byte{510: 0x55, 511: 0xAA}), stub, "data"); err == nil {
		t.Fatal("Format on a non-blank disk returned nil")
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("Format ran mke2fs on a non-blank disk")
	}
}

func TestFormat_RunsMke2fsOnBlank(t *testing.T) {
	dir := t.TempDir()
	args := filepath.Join(dir, "args")
	stub := filepath.Join(dir, "mke2fs")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\necho \"$@\" > "+args+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	dev := image(t, 2<<20, nil)
	if err := Format(dev, stub, "data"); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(args)
	if want := "-t ext4 -L data -F " + dev + "\n"; string(got) != want {
		t.Fatalf("mke2fs args = %q; want %q", got, want)
	}
}
