package datadisk

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// ErrNoExtraDisk means there is no whole disk besides the boot disk.
var ErrNoExtraDisk = errors.New("no extra disk besides the boot disk")

// RootDevice returns "major:minor" of the device holding the filesystem at
// path.
func RootDevice(path string) (string, error) {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return "", fmt.Errorf("stat %s: %w", path, err)
	}
	return fmt.Sprintf("%d:%d", unix.Major(uint64(st.Dev)), unix.Minor(uint64(st.Dev))), nil
}

// FindExtra returns /dev/NAME of the one whole disk under sysRoot ("/sys")
// that is not the disk holding rootDev ("major:minor", as from RootDevice).
// It skips virtual devices (loop, ram, zram, dm), removable ones and empty
// ones. It returns ErrNoExtraDisk when there is no such disk, and an error
// naming them when there is more than one. When rootDev is not under
// sysRoot/dev/block it returns an error instead of guessing the boot disk.
func FindExtra(sysRoot, rootDev string) (string, error) {
	boot, err := bootDisk(sysRoot, rootDev)
	if err != nil {
		return "", err
	}
	des, err := os.ReadDir(filepath.Join(sysRoot, "block"))
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	var found []string
	for _, de := range des {
		name := de.Name()
		if name == boot {
			continue
		}
		dir := filepath.Join(sysRoot, "block", name)
		resolved, err := filepath.EvalSymlinks(dir)
		if err != nil || strings.Contains(resolved, "/virtual/") {
			continue
		}
		if readAttr(dir, "removable") != "0" {
			continue
		}
		if size, err := strconv.ParseUint(readAttr(dir, "size"), 10, 64); err != nil || size == 0 {
			continue
		}
		found = append(found, "/dev/"+name)
	}
	sort.Strings(found)
	switch len(found) {
	case 0:
		return "", ErrNoExtraDisk
	case 1:
		return found[0], nil
	default:
		return "", fmt.Errorf("more than one extra disk: %s", strings.Join(found, " "))
	}
}

// bootDisk returns the name of the whole disk holding rootDev: the disk
// itself, or the parent of a partition.
func bootDisk(sysRoot, rootDev string) (string, error) {
	dir, err := filepath.EvalSymlinks(filepath.Join(sysRoot, "dev", "block", rootDev))
	if err != nil {
		return "", fmt.Errorf("the boot disk of device %s: %w", rootDev, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "partition")); err == nil {
		return filepath.Base(filepath.Dir(dir)), nil
	}
	return filepath.Base(dir), nil
}

// readAttr returns the trimmed contents of the sysfs attribute dir/name, or
// "" when it cannot be read.
func readAttr(dir, name string) string {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
