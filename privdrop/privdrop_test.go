package privdrop

import (
	"slices"
	"testing"

	"golang.org/x/sys/unix"
)

func TestSysProcAttr(t *testing.T) {
	a := SysProcAttr(2001)
	if c := a.Credential; c == nil || c.Uid != 2001 || c.Gid != 2001 || len(c.Groups) != 0 || c.NoSetGroups {
		t.Errorf("credential %+v", a.Credential)
	}
	if len(a.AmbientCaps) != 0 {
		t.Errorf("ambient caps %v, want none", a.AmbientCaps)
	}
	if b := SysProcAttr(2002, unix.CAP_NET_BIND_SERVICE); !slices.Equal(b.AmbientCaps, []uintptr{unix.CAP_NET_BIND_SERVICE}) {
		t.Errorf("ambient caps %v", b.AmbientCaps)
	}
}
