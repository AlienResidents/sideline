package daemon

import (
	"os"
	"syscall"
	"testing"
)

func TestOwnerAlive(t *testing.T) {
	old := probeOwner
	t.Cleanup(func() { probeOwner = old })

	probes := 0
	probeOwner = func(int) error { probes++; return nil }
	for _, pid := range []int{0, -1, 1 << 32} {
		if !ownerAlive(pid) {
			t.Errorf("ownerAlive(%d) = false, want true", pid)
		}
	}
	if probes != 0 {
		t.Errorf("out-of-range pids probed %d times", probes)
	}

	cases := []struct {
		err  error
		want bool
	}{
		{nil, true},
		{syscall.EPERM, true},
		{syscall.ESRCH, false},
		{syscall.EINVAL, true},
	}
	for _, c := range cases {
		probeOwner = func(int) error { return c.err }
		if got := ownerAlive(123); got != c.want {
			t.Errorf("probe %v: ownerAlive = %v, want %v", c.err, got, c.want)
		}
	}

	probeOwner = old
	if !ownerAlive(os.Getpid()) {
		t.Errorf("ownerAlive(self) = false")
	}
}
