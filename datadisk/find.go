// Package datadisk finds the data disk, formats it only when it is blank, and
// mounts it. On Azure the data disk is the one at LUN 0; elsewhere it is the
// one extra disk that is not the boot disk.
package datadisk

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrNotFound means there is no disk at LUN 0 on an Azure data disk
// controller.
var ErrNotFound = errors.New("no data disk at LUN 0")

// dataControllers are the VMBus device_ids of the storvsc controllers that
// hold data disks, from Azure's udev rules (github.com/Azure/azure-vm-utils,
// udev/80-azure-disk.rules). {f8b3781a-…} is not one: on Gen2 it holds the OS
// disk at LUN 0 and the resource disk at LUN 1.
var dataControllers = map[string]bool{
	"{f8b3781b-1e82-4818-a1c3-63d806ec15bb}": true,
	"{f8b3781c-1e82-4818-a1c3-63d806ec15bb}": true,
	"{f8b3781d-1e82-4818-a1c3-63d806ec15bb}": true,
}

// FindAzureLUN0 returns /dev/sdX for the disk at LUN 0 on an Azure data disk
// controller, looking only under sysRoot ("/sys" on a running system). It
// goes by controller and SCSI address, never by device name. It returns
// ErrNotFound when there is no such disk. When there is more than one, it
// returns an error naming them instead of picking one.
func FindAzureLUN0(sysRoot string) (string, error) {
	des, err := os.ReadDir(filepath.Join(sysRoot, "block"))
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	var found []string
	for _, de := range des {
		// /sys/block/sdX/device → …/<vmbus instance>/hostN/targetN:0:0/H:C:T:L
		scsi, err := filepath.EvalSymlinks(filepath.Join(sysRoot, "block", de.Name(), "device"))
		if err != nil {
			continue // not a SCSI disk (loop, ram, …)
		}
		addr := strings.Split(filepath.Base(scsi), ":")
		if len(addr) != 4 || addr[3] != "0" {
			continue
		}
		if dataControllers[controllerID(sysRoot, scsi)] {
			found = append(found, "/dev/"+de.Name())
		}
	}
	switch len(found) {
	case 0:
		return "", ErrNotFound
	case 1:
		return found[0], nil
	default:
		return "", fmt.Errorf("more than one data disk at LUN 0: %s", strings.Join(found, " "))
	}
}

// controllerID returns the device_id of the nearest ancestor of dir that has
// one (the VMBus device, as udev's ATTRS{device_id} finds it), or "".
func controllerID(sysRoot, dir string) string {
	root, err := filepath.EvalSymlinks(sysRoot)
	if err != nil {
		return ""
	}
	for d := filepath.Dir(dir); d != root && strings.HasPrefix(d, root); d = filepath.Dir(d) {
		if b, err := os.ReadFile(filepath.Join(d, "device_id")); err == nil {
			return strings.TrimSpace(string(b))
		}
	}
	return ""
}

// DescribeDisks returns one line per SCSI disk under sysRoot with its SCSI
// address (H:C:T:L) and controller device_id, so the serial log shows why no
// disk matched.
func DescribeDisks(sysRoot string) []string {
	des, _ := os.ReadDir(filepath.Join(sysRoot, "block"))
	var lines []string
	for _, de := range des {
		scsi, err := filepath.EvalSymlinks(filepath.Join(sysRoot, "block", de.Name(), "device"))
		if err != nil {
			continue
		}
		lines = append(lines, fmt.Sprintf("%s at SCSI %s on VMBus %s", de.Name(), filepath.Base(scsi), controllerID(sysRoot, scsi)))
	}
	return lines
}
