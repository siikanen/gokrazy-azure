package kmsg

import (
	"bytes"
	"io"
	"os"
	"testing"
)

func TestPrint_AlsoStdout(t *testing.T) {
	var b bytes.Buffer
	old := Stdout
	Stdout = &b
	t.Cleanup(func() { Stdout = old })
	Print("hvprobe: ready", "second")
	if b.String() != "hvprobe: ready\nsecond\n" {
		t.Errorf("stdout %q", b.String())
	}
}

func TestPrint_SetFile(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "kmsg")
	if err != nil {
		t.Fatal(err)
	}
	old := Stdout
	Stdout = io.Discard
	SetFile(f)
	t.Cleanup(func() { Stdout = old; SetFile(nil) })
	Print("logship: a", "b")
	if b, _ := os.ReadFile(f.Name()); string(b) != "<6>logship: a\n<6>b\n" {
		t.Errorf("kmsg file %q", b)
	}
}
