// Package logship turns syslog datagrams into Azure Monitor log records.
package logship

import (
	"strings"
	"time"
	"unicode/utf8"
)

// Record is one row of the custom table the DCR's stream feeds.
type Record struct {
	TimeGenerated string `json:"TimeGenerated"`
	Computer      string `json:"Computer"`
	Service       string `json:"Service"`
	Message       string `json:"Message"`
}

const (
	maxMessage = 32768
	maxName    = 255 // Computer and Service
	truncated  = "…[truncated]"
)

// Parse reads a datagram in Go's log/syslog format,
// "<PRI>TIMESTAMP HOSTNAME TAG[PID]: MSG". One that doesn't match is kept
// whole as the message.
func Parse(datagram []byte, received time.Time) Record {
	s := strings.TrimSuffix(string(datagram), "\n")
	r := Record{TimeGenerated: received.UTC().Format(time.RFC3339Nano), Message: s}
	if rest, ok := strings.CutPrefix(s, "<"); ok {
		if _, rest, ok := strings.Cut(rest, ">"); ok {
			if f := strings.SplitN(rest, " ", 3); len(f) == 3 {
				if head, msg, ok := strings.Cut(f[2], ": "); ok {
					if tag, _, ok := strings.Cut(head, "["); ok && tag != "" && strings.HasSuffix(head, "]") {
						r.Computer, r.Service, r.Message = f[1], tag, msg
					}
				}
			}
		}
	}
	if len(r.Message) > maxMessage {
		r.Message = cut(r.Message, maxMessage-len(truncated)) + truncated
	}
	// Copies, so a buffered record does not keep the whole datagram alive.
	r.Computer = strings.Clone(cut(r.Computer, maxName))
	r.Service = strings.Clone(cut(r.Service, maxName))
	r.Message = strings.Clone(r.Message)
	return r
}

// cut shortens s to at most n bytes without splitting a UTF-8 character.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
