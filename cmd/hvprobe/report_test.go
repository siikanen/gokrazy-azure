package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// fakeRoot builds a filesystem root under t.TempDir() holding the given
// files (path → content) and directories.
func fakeRoot(t *testing.T, files map[string]string, dirs ...string) string {
	t.Helper()
	root := t.TempDir()
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for p, content := range files {
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestReportOnHyperV(t *testing.T) {
	root := fakeRoot(t,
		map[string]string{
			"proc/sys/kernel/osrelease":     "7.3.8\n",
			"sys/class/ptp/ptp0/clock_name": "hyperv\n",
		},
		"sys/bus/vmbus/devices/a", "sys/bus/vmbus/devices/b", "sys/bus/vmbus/devices/c",
		"sys/block/loop0", "sys/block/loop7", "sys/block/ram0", "sys/block/zram0", "sys/block/sda", "sys/block/sdb",
		"sys/class/net/eth0", "sys/class/net/lo",
	)
	want := []string{
		"hvprobe: kernel 7.3.8",
		"hvprobe: vmbus 3 devices",
		"hvprobe: block sda sdb",
		"hvprobe: net eth0 lo",
		"hvprobe: ptp hyperv",
		"hvprobe: ready",
	}
	if got := Report(root); !slices.Equal(got, want) {
		t.Errorf("Report() =\n%q\nwant\n%q", got, want)
	}
}

func TestReportWithoutVMBus(t *testing.T) {
	root := fakeRoot(t, nil, "sys/block/nvme0n1")
	want := []string{
		"hvprobe: kernel unknown",
		"hvprobe: vmbus absent",
		"hvprobe: block nvme0n1",
		"hvprobe: net none",
		"hvprobe: ptp none",
		"hvprobe: ready",
	}
	if got := Report(root); !slices.Equal(got, want) {
		t.Errorf("Report() =\n%q\nwant\n%q", got, want)
	}
}

func TestReportEmptyVMBus(t *testing.T) {
	root := fakeRoot(t, nil, "sys/bus/vmbus/devices")
	if got := Report(root)[1]; got != "hvprobe: vmbus 0 devices" {
		t.Errorf("vmbus line = %q, want %q", got, "hvprobe: vmbus 0 devices")
	}
}

func TestReportOnlyVirtualBlockDevices(t *testing.T) {
	root := fakeRoot(t, nil, "sys/block/loop0", "sys/block/ram0")
	if got := Report(root)[2]; got != "hvprobe: block none" {
		t.Errorf("block line = %q, want %q", got, "hvprobe: block none")
	}
}

func TestReportPTPClocks(t *testing.T) {
	root := fakeRoot(t, map[string]string{
		"sys/class/ptp/ptp0/clock_name": "KVM virtual PTP\n",
		"sys/class/ptp/ptp1/clock_name": "hyperv\n",
	})
	if got := Report(root)[4]; got != "hvprobe: ptp KVM virtual PTP, hyperv" {
		t.Errorf("ptp line = %q", got)
	}
}
