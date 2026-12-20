package datadisk

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// blockDev describes one block device in a fake /sys.
type blockDev struct {
	name      string
	devPath   string // under devices/, e.g. "pci0000:00/0000:00:10.0/block/sda"
	majMin    string // the whole disk's "major:minor"
	removable string
	size      string
	parts     map[string]string // partition name → "major:minor"
}

// fakeBlockSys builds a /sys with a real directory under devices/ for each
// disk and partition, block/NAME linking to the disk, and dev/block/MAJ:MIN
// linking to the disk or partition.
func fakeBlockSys(t *testing.T, disks ...blockDev) string {
	t.Helper()
	root := t.TempDir()
	for _, d := range []string{"block", "dev/block"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, s string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(s+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	link := func(target, name string) {
		t.Helper()
		if err := os.Symlink(target, name); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range disks {
		dir := filepath.Join(root, "devices", d.devPath)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		write(filepath.Join(dir, "removable"), d.removable)
		write(filepath.Join(dir, "size"), d.size)
		write(filepath.Join(dir, "dev"), d.majMin)
		link(filepath.Join("..", "devices", d.devPath), filepath.Join(root, "block", d.name))
		link(filepath.Join("..", "..", "devices", d.devPath), filepath.Join(root, "dev", "block", d.majMin))
		for p, mm := range d.parts {
			pdir := filepath.Join(dir, p)
			if err := os.MkdirAll(pdir, 0o755); err != nil {
				t.Fatal(err)
			}
			write(filepath.Join(pdir, "partition"), strings.TrimPrefix(p, d.name))
			write(filepath.Join(pdir, "dev"), mm)
			link(filepath.Join("..", "..", "devices", d.devPath, p), filepath.Join(root, "dev", "block", mm))
		}
	}
	return root
}

func scsiDisk(name, majMin, size string, parts map[string]string) blockDev {
	return blockDev{
		name:      name,
		devPath:   "pci0000:00/0000:00:10.0/host0/target0:0:0/0:0:0:0/block/" + name,
		majMin:    majMin,
		removable: "0",
		size:      size,
		parts:     parts,
	}
}

func TestFindExtra(t *testing.T) {
	bootSda := scsiDisk("sda", "8:0", "16777216", map[string]string{"sda1": "8:1", "sda2": "8:2"})
	sdb := scsiDisk("sdb", "8:16", "2097152", nil)
	sdc := scsiDisk("sdc", "8:32", "2097152", nil)
	for _, c := range []struct {
		name    string
		disks   []blockDev
		rootDev string
		want    string
		wantErr string // a substring; "" means no error
		noExtra bool   // the error is ErrNoExtraDisk
	}{
		{
			name:    "boot sda, extra sdb",
			disks:   []blockDev{bootSda, sdb},
			rootDev: "8:2",
			want:    "/dev/sdb",
		},
		{
			name: "the data disk came up first",
			disks: []blockDev{
				scsiDisk("sda", "8:0", "2097152", nil),
				scsiDisk("sdb", "8:16", "16777216", map[string]string{"sdb1": "8:17", "sdb2": "8:18"}),
			},
			rootDev: "8:18",
			want:    "/dev/sda",
		},
		{
			name: "boot nvme0n1, extra vda",
			disks: []blockDev{
				{
					name: "nvme0n1", devPath: "pci0000:00/0000:00:04.0/nvme/nvme0/nvme0n1", majMin: "259:0",
					removable: "0", size: "16777216",
					parts: map[string]string{"nvme0n1p1": "259:1", "nvme0n1p2": "259:2"},
				},
				{
					name: "vda", devPath: "pci0000:00/0000:00:05.0/virtio2/block/vda", majMin: "252:0",
					removable: "0", size: "2097152",
				},
			},
			rootDev: "259:2",
			want:    "/dev/vda",
		},
		{
			name:    "boot sda only",
			disks:   []blockDev{bootSda},
			rootDev: "8:2",
			wantErr: "no extra disk",
			noExtra: true,
		},
		{
			name: "only a CD drive, a loop device and an empty disk besides",
			disks: []blockDev{
				bootSda,
				{
					name: "sr0", devPath: "pci0000:00/0000:00:01.1/ata2/host1/target1:0:0/1:0:0:0/block/sr0", majMin: "11:0",
					removable: "1", size: "0",
				},
				{name: "loop0", devPath: "virtual/block/loop0", majMin: "7:0", removable: "0", size: "1024"},
				scsiDisk("sdc", "8:32", "0", nil),
			},
			rootDev: "8:2",
			wantErr: "no extra disk",
			noExtra: true,
		},
		{
			// Proxmox's cloud-init drive: a removable CD with a medium in it.
			name: "a removable drive with a medium, besides one extra disk",
			disks: []blockDev{
				bootSda,
				{
					name: "sr0", devPath: "pci0000:00/0000:00:01.1/ata2/host1/target1:0:0/1:0:0:0/block/sr0", majMin: "11:0",
					removable: "1", size: "8192",
				},
				sdb,
			},
			rootDev: "8:2",
			want:    "/dev/sdb",
		},
		{
			name:    "two extra disks",
			disks:   []blockDev{bootSda, sdc, sdb},
			rootDev: "8:2",
			wantErr: "more than one extra disk: /dev/sdb /dev/sdc",
		},
		{
			name:    "the root device is not there",
			disks:   []blockDev{bootSda, sdb},
			rootDev: "9:9",
			wantErr: "9:9",
		},
		{
			name:    "the root is a whole disk",
			disks:   []blockDev{scsiDisk("sda", "8:0", "16777216", nil), sdb},
			rootDev: "8:0",
			want:    "/dev/sdb",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := fakeBlockSys(t, c.disks...)
			got, err := FindExtra(root, c.rootDev)
			if c.wantErr == "" {
				if err != nil || got != c.want {
					t.Fatalf("FindExtra = %q, %v; want %q", got, err, c.want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("FindExtra = %q, %v; want an error containing %q", got, err, c.wantErr)
			}
			if errors.Is(err, ErrNoExtraDisk) != c.noExtra {
				t.Fatalf("errors.Is(%v, ErrNoExtraDisk) = %v, want %v", err, !c.noExtra, c.noExtra)
			}
		})
	}
}

func TestErrNoExtraDiskText(t *testing.T) {
	// The console prints this text as it is.
	if got := ErrNoExtraDisk.Error(); got != "no extra disk besides the boot disk" {
		t.Fatalf("ErrNoExtraDisk = %q", got)
	}
}

func TestRootDevice(t *testing.T) {
	got, err := RootDevice(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[0-9]+:[0-9]+$`).MatchString(got) {
		t.Fatalf("RootDevice = %q, want major:minor", got)
	}
}
