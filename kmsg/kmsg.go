// Package kmsg writes lines to the kernel log, so they reach the serial
// console: locally in QEMU, and on Azure in boot diagnostics. gokrazy sends
// service output only to its own web UI, not to the console. Each line also
// goes to stdout: that copy is what gokrazy forwards to remote syslog.
package kmsg

import (
	"fmt"
	"io"
	"os"
)

// Stdout receives a copy of every line; tests replace it.
var Stdout io.Writer = os.Stdout

var file *os.File

// SetFile makes Print write its kernel log copy to f instead of opening
// /dev/kmsg, for a process that may not open it but was given it by its
// parent. nil goes back to opening /dev/kmsg.
func SetFile(f *os.File) { file = f }

// Print writes each line to Stdout and as one KERN_INFO record to /dev/kmsg.
// With no SetFile and /dev/kmsg not openable (tests, a development
// machine), only the stdout copy is written.
func Print(lines ...string) {
	for _, l := range lines {
		fmt.Fprintln(Stdout, l)
	}
	f := file
	if f == nil {
		var err error
		if f, err = os.OpenFile("/dev/kmsg", os.O_WRONLY, 0); err != nil {
			return
		}
		defer f.Close()
	}
	for _, l := range lines {
		// One record per write; <6> is KERN_INFO.
		f.Write([]byte("<6>" + l + "\n"))
	}
}
