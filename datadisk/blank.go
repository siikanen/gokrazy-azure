package datadisk

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
)

// IsBlank reports whether the first 1 MiB of dev is all zero. A device
// shorter than that is an error, never blank.
func IsBlank(dev string) (bool, error) {
	f, err := os.Open(dev)
	if err != nil {
		return false, err
	}
	defer f.Close()
	buf := make([]byte, 1<<20)
	if _, err := io.ReadFull(f, buf); err != nil {
		return false, fmt.Errorf("reading %s: %w", dev, err)
	}
	return bytes.Equal(buf, make([]byte, len(buf))), nil
}

// HasExt4 reports whether dev carries the ext2/3/4 superblock magic 0xEF53
// (little-endian at byte offset 1080).
func HasExt4(dev string) (bool, error) {
	f, err := os.Open(dev)
	if err != nil {
		return false, err
	}
	defer f.Close()
	magic := make([]byte, 2)
	if _, err := f.ReadAt(magic, 1080); err != nil {
		return false, fmt.Errorf("reading %s: %w", dev, err)
	}
	return magic[0] == 0x53 && magic[1] == 0xEF, nil
}

// Format makes an ext4 file system labelled label on dev with the mke2fs
// binary at path mke2fs. It refuses unless IsBlank(dev), so it can never
// destroy data.
func Format(dev, mke2fs, label string) error {
	blank, err := IsBlank(dev)
	if err != nil {
		return err
	}
	if !blank {
		return fmt.Errorf("refusing to format %s: not blank", dev)
	}
	if out, err := exec.Command(mke2fs, "-t", "ext4", "-L", label, "-F", dev).CombinedOutput(); err != nil {
		return fmt.Errorf("mke2fs %s: %v: %s", dev, err, out)
	}
	return nil
}
