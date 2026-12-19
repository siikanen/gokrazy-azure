package main

import (
	"context"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// goalStateXML is a goal state as the WireServer returns it, trimmed to the
// elements we read and their neighbours, so the parser must pick the right ones.
const goalStateXML = `<?xml version="1.0" encoding="utf-8"?>
<GoalState xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xsi:noNamespaceSchemaLocation="goalstate10.xsd">
  <Version>2012-11-30</Version>
  <Incarnation>3</Incarnation>
  <Machine><ExpectedState>Started</ExpectedState></Machine>
  <Container>
    <ContainerId>7b324f53-983a-43bc-b919-1775d6077608</ContainerId>
    <RoleInstanceList>
      <RoleInstance>
        <InstanceId>fbb84507-46cd-4f4e-bd78-a2edaa9d059b._vm</InstanceId>
        <State>Started</State>
      </RoleInstance>
    </RoleInstanceList>
  </Container>
</GoalState>`

func TestParseGoalState(t *testing.T) {
	gs, err := ParseGoalState(strings.NewReader(goalStateXML))
	if err != nil {
		t.Fatal(err)
	}
	want := GoalState{
		Incarnation: "3",
		ContainerID: "7b324f53-983a-43bc-b919-1775d6077608",
		InstanceID:  "fbb84507-46cd-4f4e-bd78-a2edaa9d059b._vm",
	}
	if gs != want {
		t.Errorf("got %+v, want %+v", gs, want)
	}
}

func TestParseGoalStateMissingField(t *testing.T) {
	noInstance := strings.Replace(goalStateXML, "<InstanceId>fbb84507-46cd-4f4e-bd78-a2edaa9d059b._vm</InstanceId>", "", 1)
	if _, err := ParseGoalState(strings.NewReader(noInstance)); err == nil {
		t.Error("want an error when InstanceId is missing")
	}
	if _, err := ParseGoalState(strings.NewReader("<html>not xml")); err == nil {
		t.Error("want an error for a body that is not a goal state")
	}
}

func TestHealthReport(t *testing.T) {
	gs := GoalState{Incarnation: "3", ContainerID: "c<1>", InstanceID: "i&2"}
	var h struct {
		Incarnation string `xml:"GoalStateIncarnation"`
		ContainerID string `xml:"Container>ContainerId"`
		InstanceID  string `xml:"Container>RoleInstanceList>Role>InstanceId"`
		State       string `xml:"Container>RoleInstanceList>Role>Health>State"`
	}
	b := HealthReport(gs)
	if err := xml.Unmarshal(b, &h); err != nil {
		t.Fatalf("report is not well-formed XML (values must be escaped): %v\n%s", err, b)
	}
	if h.Incarnation != "3" || h.ContainerID != "c<1>" || h.InstanceID != "i&2" || h.State != "Ready" {
		t.Errorf("got %+v from\n%s", h, b)
	}
}

func TestOnAzure(t *testing.T) {
	for _, tc := range []struct {
		name, tag string
		want      bool
	}{
		{"azure", azureAssetTag + "\n", true},
		{"qemu", "\n", false},
		{"other", "Default string\n", false},
		{"absent", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if tc.tag != "" {
				d := filepath.Join(root, "sys/class/dmi/id")
				os.MkdirAll(d, 0o755)
				os.WriteFile(filepath.Join(d, "chassis_asset_tag"), []byte(tc.tag), 0o644)
			}
			if got := OnAzure(root); got != tc.want {
				t.Errorf("OnAzure = %v, want %v", got, tc.want)
			}
		})
	}
}

// fakeWireServer answers like the WireServer and records the health post.
func fakeWireServer(t *testing.T, goalStatus, healthStatus int, posted *string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if v := r.Header.Get("x-ms-version"); v != "2012-11-30" {
			t.Errorf("%s %s: x-ms-version %q", r.Method, r.URL, v)
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/machine/" && r.URL.RawQuery == "comp=goalstate":
			w.WriteHeader(goalStatus)
			io.WriteString(w, goalStateXML)
		case r.Method == http.MethodPost && r.URL.Path == "/machine" && r.URL.RawQuery == "comp=health":
			if ct := r.Header.Get("Content-Type"); ct != "text/xml;charset=utf-8" {
				t.Errorf("health Content-Type %q", ct)
			}
			if r.Header.Get("x-ms-agent-name") == "" {
				t.Error("health post has no x-ms-agent-name")
			}
			b, _ := io.ReadAll(r.Body)
			*posted = string(b)
			w.WriteHeader(healthStatus)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

func TestReportReady(t *testing.T) {
	var posted string
	srv := fakeWireServer(t, http.StatusOK, http.StatusOK, &posted)
	defer srv.Close()
	gs, err := ReportReady(context.Background(), srv.Client(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if gs.Incarnation != "3" {
		t.Errorf("incarnation %q", gs.Incarnation)
	}
	for _, want := range []string{"<GoalStateIncarnation>3</GoalStateIncarnation>", "7b324f53-983a-43bc-b919-1775d6077608", "fbb84507-46cd-4f4e-bd78-a2edaa9d059b._vm", "<State>Ready</State>"} {
		if !strings.Contains(posted, want) {
			t.Errorf("health post lacks %s:\n%s", want, posted)
		}
	}
}

func TestReportReadyErrors(t *testing.T) {
	var posted string
	for _, tc := range []struct {
		name         string
		goal, health int
	}{
		{"goal state unavailable", http.StatusServiceUnavailable, http.StatusOK},
		{"health rejected", http.StatusOK, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := fakeWireServer(t, tc.goal, tc.health, &posted)
			defer srv.Close()
			if _, err := ReportReady(context.Background(), srv.Client(), srv.URL); err == nil {
				t.Error("want an error")
			}
		})
	}
	// Nothing listening: the network is not up yet.
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	if _, err := ReportReady(context.Background(), http.DefaultClient, url); err == nil {
		t.Error("want an error when the WireServer cannot be reached")
	}
}
