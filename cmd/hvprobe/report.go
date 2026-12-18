package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Report describes what the guest sees, reading only files under root ("/"
// on a running system). It touches no network, so it completes even when
// DHCP never answers. The last line is always "hvprobe: ready".
func Report(root string) []string {
	kernel := "unknown"
	if b, err := os.ReadFile(filepath.Join(root, "proc/sys/kernel/osrelease")); err == nil {
		if s := strings.TrimSpace(string(b)); s != "" {
			kernel = s
		}
	}

	vmbus := "absent"
	if names, err := entries(root, "sys/bus/vmbus/devices"); err == nil {
		vmbus = fmt.Sprintf("%d devices", len(names))
	}

	return []string{
		"hvprobe: kernel " + kernel,
		"hvprobe: vmbus " + vmbus,
		"hvprobe: block " + listOrNone(root, "sys/block", "loop", "ram", "zram"),
		"hvprobe: net " + listOrNone(root, "sys/class/net"),
		"hvprobe: ptp " + ptpClocks(root),
		"hvprobe: ready",
	}
}

// ptpClocks joins the clock_name of every PTP clock, or returns "none". On
// Azure one of them is "hyperv", the host's clock that hvclock follows.
func ptpClocks(root string) string {
	all, _ := entries(root, "sys/class/ptp")
	var names []string
	for _, n := range all {
		if !strings.HasPrefix(n, "ptp") {
			continue
		}
		if b, err := os.ReadFile(filepath.Join(root, "sys/class/ptp", n, "clock_name")); err == nil {
			names = append(names, strings.TrimSpace(string(b)))
		}
	}
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

// entries returns the sorted names in root/dir.
func entries(root, dir string) ([]string, error) {
	des, err := os.ReadDir(filepath.Join(root, dir))
	if err != nil {
		return nil, err
	}
	names := make([]string, len(des))
	for i, de := range des {
		names[i] = de.Name()
	}
	return names, nil
}

// listOrNone joins the names in root/dir, leaving out those that start with
// one of skip, or returns "none".
func listOrNone(root, dir string, skip ...string) string {
	all, _ := entries(root, dir)
	var names []string
	for _, n := range all {
		if !slices.ContainsFunc(skip, func(p string) bool { return strings.HasPrefix(n, p) }) {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, " ")
}
