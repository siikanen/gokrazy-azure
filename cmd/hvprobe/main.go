// Hvprobe writes what the guest sees (kernel, VMBus devices, disks, network
// interfaces) to the kernel log, so it shows on the serial console: locally in
// QEMU, and on Azure in boot diagnostics. Then it keeps running so that
// gokrazy does not restart it.
package main

import (
	"time"

	"github.com/siikanen/gokrazy-azure/kmsg"
)

func main() {
	kmsg.Print(Report("/")...)
	// A bare select{} would let the Go runtime exit with "all goroutines are
	// asleep", and gokrazy would restart hvprobe over and over.
	for {
		time.Sleep(time.Hour)
	}
}
