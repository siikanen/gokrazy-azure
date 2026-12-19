package logship

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var t0 = time.Date(2026, 12, 15, 10, 0, 0, 123, time.FixedZone("x", 3600))

func TestParse_GoSyslog(t *testing.T) {
	r := Parse([]byte("<14>2026-12-15T09:00:00Z hvdemo hvprobe[1]: hvprobe: ready\n"), t0)
	want := Record{TimeGenerated: "2026-12-15T09:00:00.000000123Z", Computer: "hvdemo",
		Service: "hvprobe", Message: "hvprobe: ready"}
	if r != want {
		t.Errorf("got %+v, want %+v", r, want)
	}
}

func TestParse_NoTag(t *testing.T) {
	if r := Parse([]byte("garbage without a header"), t0); r.Service != "" || r.Message != "garbage without a header" {
		t.Errorf("got %+v", r)
	}
}

func TestParse_Truncates(t *testing.T) {
	r := Parse([]byte("<14>2026-12-15T09:00:00Z h s[1]: "+strings.Repeat("é", 40000)), t0)
	if len(r.Message) > 32768 || !strings.HasSuffix(r.Message, "…[truncated]") || !utf8.ValidString(r.Message) {
		t.Errorf("len %d, suffix %q", len(r.Message), r.Message[len(r.Message)-20:])
	}
}

func TestParse_CapsComputerAndService(t *testing.T) {
	long := strings.Repeat("a", 1000)
	r := Parse([]byte("<14>2026-12-15T09:00:00Z "+long+" "+long+"[1]: hi"), t0)
	if len(r.Computer) != 255 || len(r.Service) != 255 || r.Message != "hi" {
		t.Errorf("Computer %d, Service %d bytes, Message %q", len(r.Computer), len(r.Service), r.Message)
	}
}
