// Package privdrop starts child processes as an unprivileged user.
package privdrop

import "syscall"

// SysProcAttr makes a child start as id:id with no supplementary groups,
// keeping only caps (as ambient capabilities) from this process's root.
func SysProcAttr(id int, caps ...uintptr) *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		Credential:  &syscall.Credential{Uid: uint32(id), Gid: uint32(id), Groups: []uint32{}},
		AmbientCaps: caps,
	}
}
