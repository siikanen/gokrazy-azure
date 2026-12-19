package datadisk

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// Controller device_ids from Azure's udev rules (azure-vm-utils
// udev/80-azure-disk.rules).
const (
	gen1OS  = "{00000000-0000-8899-0000-000000000000}"
	gen1Res = "{00000000-0001-8899-0000-000000000000}"
	scsi0   = "{f8b3781a-1e82-4818-a1c3-63d806ec15bb}" // Gen2: LUN 0 OS, LUN 1 resource
	scsi1   = "{f8b3781b-1e82-4818-a1c3-63d806ec15bb}" // data
	scsi2   = "{f8b3781c-1e82-4818-a1c3-63d806ec15bb}" // data
)

type disk struct {
	name     string // sdX
	host     int
	lun      int
	deviceID string
}

// fakeSys builds a sysfs root under t.TempDir() laid out like a Hyper-V guest:
// devices/.../VMBUS:00/<instance>/{device_id,hostN/targetN:0:0/N:0:0:L/block/sdX}
// with block/sdX → the disk dir and the disk's device → its SCSI device dir.
func fakeSys(t *testing.T, disks ...disk) string {
	t.Helper()
	root := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(root, "block"), 0o755))
	for i, d := range disks {
		vmbusDev := filepath.Join(root, "devices/LNXSYSTM:00/LNXSYBUS:00/ACPI0004:00/VMBUS:00", "instance"+string(rune('a'+i)))
		scsiDev := filepath.Join(vmbusDev, fmt.Sprintf("host%d/target%d:0:0/%d:0:0:%d", d.host, d.host, d.host, d.lun))
		blockDir := filepath.Join(scsiDev, "block", d.name)
		must(os.MkdirAll(blockDir, 0o755))
		must(os.WriteFile(filepath.Join(vmbusDev, "device_id"), []byte(d.deviceID+"\n"), 0o644))
		rel, err := filepath.Rel(blockDir, scsiDev)
		must(err)
		must(os.Symlink(rel, filepath.Join(blockDir, "device")))
		rel, err = filepath.Rel(filepath.Join(root, "block"), blockDir)
		must(err)
		must(os.Symlink(rel, filepath.Join(root, "block", d.name)))
	}
	return root
}

func TestFindDataDisk_AzureLUN0(t *testing.T) {
	root := fakeSys(t,
		disk{"sda", 0, 0, gen1OS},
		disk{"sdb", 1, 0, gen1Res},
		disk{"sdc", 3, 0, scsi1},
	)
	got, err := FindAzureLUN0(root)
	if err != nil || got != "/dev/sdc" {
		t.Fatalf("FindAzureLUN0 = %q, %v; want /dev/sdc", got, err)
	}
}

func TestFindDataDisk_Gen2(t *testing.T) {
	// Gen2: OS and resource disks share controller scsi0 at LUN 0 and 1.
	root := fakeSys(t,
		disk{"sda", 0, 0, scsi0},
		disk{"sdb", 0, 1, scsi0},
		disk{"sdc", 1, 0, scsi1},
	)
	got, err := FindAzureLUN0(root)
	if err != nil || got != "/dev/sdc" {
		t.Fatalf("FindAzureLUN0 = %q, %v; want /dev/sdc", got, err)
	}
}

func TestFindDataDisk_IgnoresOtherLUNs(t *testing.T) {
	root := fakeSys(t,
		disk{"sda", 0, 0, scsi0},
		disk{"sdc", 1, 1, scsi1},
	)
	if got, err := FindAzureLUN0(root); !errors.Is(err, ErrNotFound) {
		t.Fatalf("FindAzureLUN0 = %q, %v; want ErrNotFound", got, err)
	}
}

func TestFindDataDisk_None(t *testing.T) {
	root := fakeSys(t,
		disk{"sda", 0, 0, scsi0},
		disk{"sdb", 0, 1, scsi0},
	)
	if got, err := FindAzureLUN0(root); !errors.Is(err, ErrNotFound) {
		t.Fatalf("FindAzureLUN0 = %q, %v; want ErrNotFound", got, err)
	}
}

func TestFindDataDisk_NotByName(t *testing.T) {
	root := fakeSys(t,
		disk{"sda", 0, 0, gen1OS},
		disk{"sdb", 3, 0, scsi1},
		disk{"sdc", 1, 0, gen1Res},
	)
	got, err := FindAzureLUN0(root)
	if err != nil || got != "/dev/sdb" {
		t.Fatalf("FindAzureLUN0 = %q, %v; want /dev/sdb", got, err)
	}
}

func TestFindDataDisk_AmbiguousRefuses(t *testing.T) {
	root := fakeSys(t,
		disk{"sdc", 1, 0, scsi1},
		disk{"sdd", 2, 0, scsi2},
	)
	got, err := FindAzureLUN0(root)
	if err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("FindAzureLUN0 = %q, %v; want an ambiguity error", got, err)
	}
}

func TestFindDataDisk_NoSysBlock(t *testing.T) {
	if _, err := FindAzureLUN0(t.TempDir()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v; want ErrNotFound", err)
	}
}

func TestDescribeDisks(t *testing.T) {
	root := fakeSys(t,
		disk{"sda", 0, 0, scsi0},
		disk{"sdc", 1, 2, scsi1},
	)
	got := DescribeDisks(root)
	want := []string{
		"sda at SCSI 0:0:0:0 on VMBus " + scsi0,
		"sdc at SCSI 1:0:0:2 on VMBus " + scsi1,
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("DescribeDisks = %q; want %q", got, want)
	}
}
