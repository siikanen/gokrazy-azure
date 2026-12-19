package main

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// The WireServer protocol as Microsoft documents it for images without a
// provisioning agent:
// https://learn.microsoft.com/azure/virtual-machines/linux/no-agent
const (
	wireServer      = "http://168.63.129.16"
	wireAPIVersion  = "2012-11-30"
	agentName       = "gokrazy-azureready"
	maxResponseSize = 1 << 20
)

// azureAssetTag is the DMI chassis asset tag of every Azure VM. cloud-init
// uses the same value to detect Azure. A Hyper-V VM elsewhere (or QEMU's
// Hyper-V emulation) does not carry it.
const azureAssetTag = "7783-7084-3265-9085-8269-3286-77"

// OnAzure reports whether the machine whose /sys is under root is an Azure VM.
func OnAzure(root string) bool {
	b, err := os.ReadFile(filepath.Join(root, "sys/class/dmi/id/chassis_asset_tag"))
	return err == nil && strings.TrimSpace(string(b)) == azureAssetTag
}

// GoalState holds the three values the ready report has to echo back.
type GoalState struct {
	Incarnation string
	ContainerID string
	InstanceID  string
}

// ParseGoalState parses the WireServer's goal state document.
func ParseGoalState(r io.Reader) (GoalState, error) {
	var doc struct {
		Incarnation string `xml:"Incarnation"`
		ContainerID string `xml:"Container>ContainerId"`
		InstanceID  string `xml:"Container>RoleInstanceList>RoleInstance>InstanceId"`
	}
	if err := xml.NewDecoder(r).Decode(&doc); err != nil {
		return GoalState{}, fmt.Errorf("parsing goal state: %w", err)
	}
	gs := GoalState{
		Incarnation: strings.TrimSpace(doc.Incarnation),
		ContainerID: strings.TrimSpace(doc.ContainerID),
		InstanceID:  strings.TrimSpace(doc.InstanceID),
	}
	if gs.Incarnation == "" || gs.ContainerID == "" || gs.InstanceID == "" {
		return GoalState{}, fmt.Errorf("goal state lacks Incarnation, ContainerId or InstanceId: %+v", gs)
	}
	return gs, nil
}

// HealthReport returns the document that tells Azure the VM is ready.
func HealthReport(gs GoalState) []byte {
	type health struct {
		State string `xml:"State"`
	}
	type role struct {
		InstanceID string `xml:"InstanceId"`
		Health     health `xml:"Health"`
	}
	doc := struct {
		XMLName     xml.Name `xml:"Health"`
		Incarnation string   `xml:"GoalStateIncarnation"`
		ContainerID string   `xml:"Container>ContainerId"`
		Roles       []role   `xml:"Container>RoleInstanceList>Role"`
	}{
		Incarnation: gs.Incarnation,
		ContainerID: gs.ContainerID,
		Roles:       []role{{InstanceID: gs.InstanceID, Health: health{State: "Ready"}}},
	}
	b, err := xml.Marshal(doc)
	if err != nil {
		panic(err) // only strings: cannot fail
	}
	return append([]byte(xml.Header), b...)
}

// ReportReady makes one attempt: fetch the goal state from the WireServer at
// base, then post the ready report for it.
func ReportReady(ctx context.Context, c *http.Client, base string) (GoalState, error) {
	body, err := do(ctx, c, http.MethodGet, base+"/machine/?comp=goalstate", nil)
	if err != nil {
		return GoalState{}, fmt.Errorf("goal state: %w", err)
	}
	gs, err := ParseGoalState(bytes.NewReader(body))
	if err != nil {
		return GoalState{}, err
	}
	if _, err := do(ctx, c, http.MethodPost, base+"/machine?comp=health", HealthReport(gs)); err != nil {
		return gs, fmt.Errorf("health report: %w", err)
	}
	return gs, nil
}

// do sends one WireServer request and returns the response body, or an
// error if the status is not 200 OK.
func do(ctx context.Context, c *http.Client, method, url string, body []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("x-ms-version", wireAPIVersion)
	req.Header.Set("x-ms-agent-name", agentName)
	if body != nil {
		req.Header.Set("Content-Type", "text/xml;charset=utf-8")
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseSize))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New(resp.Status)
	}
	return b, nil
}
