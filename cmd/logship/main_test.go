package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/siikanen/gokrazy-azure/imds"
)

func TestFlags(t *testing.T) {
	if _, err := parseFlags([]string{"-endpoint", "https://x"}); err == nil || !strings.Contains(err.Error(), "-dcr") {
		t.Errorf("endpoint without dcr: err = %v", err)
	}
	if _, err := parseFlags([]string{"-endpoint", "https://x", "-dcr", "dcr-1"}); err == nil || !strings.Contains(err.Error(), "-stream") {
		t.Errorf("endpoint without stream: err = %v", err)
	}
	c, err := parseFlags([]string{"-endpoint", "https://x", "-dcr", "dcr-1", "-stream", "Custom-Test_CL"})
	if err != nil || c.stream != "Custom-Test_CL" || c.imds != "http://169.254.169.254" || c.clientID != "" {
		t.Errorf("defaults %+v err %v", c, err)
	}
}

func TestFromUserData(t *testing.T) {
	base := config{stream: "Custom-Test_CL", imds: "http://169.254.169.254"}
	withFlagID := base
	withFlagID.clientID = "flag-id"
	full := `{"logs":{"endpoint":"https://e.example","dcr":"dcr-1"},"identity_client_id":"id-1"}`
	for _, tc := range []struct {
		name, data string
		c, want    config
		err        bool
	}{
		{name: "empty", data: ``, c: base, want: base},
		{name: "no logs", data: `{"vault":"kv","root":"r"}`, c: base, want: base},
		{name: "logs", data: full, c: base,
			want: config{endpoint: "https://e.example", dcr: "dcr-1", stream: "Custom-Test_CL", clientID: "id-1", imds: "http://169.254.169.254"}},
		{name: "flag client id wins", data: full, c: withFlagID,
			want: config{endpoint: "https://e.example", dcr: "dcr-1", stream: "Custom-Test_CL", clientID: "flag-id", imds: "http://169.254.169.254"}},
		{name: "http endpoint", data: `{"logs":{"endpoint":"http://e.example","dcr":"dcr-1"}}`, c: base, err: true},
		{name: "no dcr", data: `{"logs":{"endpoint":"https://e.example"}}`, c: base, err: true},
		{name: "not an object", data: `[1]`, c: base, err: true},
		{name: "null", data: `null`, c: base, err: true},
		{name: "logs not an object", data: `{"logs":"x"}`, c: base, err: true},
	} {
		got, err := fromUserData(tc.c, []byte(tc.data))
		if tc.err {
			if err == nil {
				t.Errorf("%s: no error, got %+v", tc.name, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("%s: got %+v, %v; want %+v", tc.name, got, err, tc.want)
		}
	}
}

func TestBeforeDrop(t *testing.T) {
	flagged := config{endpoint: "https://x", dcr: "dcr-1", stream: "s", imds: imds.DefaultURL}
	bare := config{stream: "s", imds: imds.DefaultURL}
	testIMDS := config{stream: "s", imds: "http://127.0.0.1:1234"}
	for _, tc := range []struct {
		name    string
		c       config
		onAzure bool
		want    string
	}{
		{"endpoint by flag, not on Azure", flagged, false, ""},
		{"no endpoint, on Azure", bare, true, ""},
		{"no endpoint, not on Azure", bare, false, "logship: no endpoint and not on Azure, not shipping"},
		{"no endpoint, test metadata service", testIMDS, false, ""},
	} {
		if got := beforeDrop(tc.c, tc.onAzure); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestSettle(t *testing.T) {
	logs := `{"logs":{"endpoint":"https://e.example","dcr":"dcr-1"}}`
	for _, tc := range []struct {
		name, data string
		c          config
		want       string
	}{
		{"no user data", ``, config{stream: "s"}, "logship: no endpoint, not shipping"},
		{"no logs", `{"vault":"kv"}`, config{stream: "s"}, "logship: no endpoint, not shipping"},
		{"bad user data", `[1]`, config{stream: "s"}, "logship: user data: "},
		{"no stream", logs, config{}, "logship: logs in user data need -stream"},
		{"ships", logs, config{stream: "s"}, ""},
	} {
		got, line := settle(tc.c, []byte(tc.data))
		if tc.want == "" {
			if line != "" || got.endpoint != "https://e.example" || got.dcr != "dcr-1" {
				t.Errorf("%s: %+v, %q", tc.name, got, line)
			}
			continue
		}
		if !strings.HasPrefix(line, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, line, tc.want)
		}
	}
	if _, line := settle(config{stream: "s"}, []byte(`[1]`)); !strings.HasSuffix(line, ", not shipping") {
		t.Errorf("bad user data: %q", line)
	}
}

func TestWaitUserData(t *testing.T) {
	now := time.Unix(0, 0)
	tries := 0
	fetch := func(context.Context) ([]byte, error) {
		tries++
		if tries < 30 { // 29 failures, 5 s apart: 140 s
			return nil, errors.New("down")
		}
		return []byte("ok"), nil
	}
	var slept []time.Duration
	sleep := func(d time.Duration) { slept = append(slept, d); now = now.Add(d) }
	var lines []string
	got := waitUserData(fetch, sleep, func() time.Time { return now }, func(l string) { lines = append(lines, l) })
	if string(got) != "ok" || tries != 30 || len(slept) != 29 || slept[0] != 5*time.Second {
		t.Errorf("got %q after %d tries, slept %v", got, tries, slept)
	}
	want := []string{"logship: user data: down", "logship: user data: down", "logship: user data: down"} // at 0, 60 and 120 s
	if strings.Join(lines, "|") != strings.Join(want, "|") {
		t.Errorf("lines %q, want %q", lines, want)
	}
}
