package datadisk

import (
	"fmt"
	"syscall"
)

// Mount mounts the ext4 file system on dev at target, nosuid, nodev and
// noatime.
func Mount(dev, target string) error {
	if err := syscall.Mount(dev, target, "ext4", syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOATIME, ""); err != nil {
		return fmt.Errorf("mount %s on %s: %w", dev, target, err)
	}
	return nil
}
