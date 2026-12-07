package daemon

import (
	"errors"
	"syscall"

	"github.com/AlienResidents/sideline/internal/model"
)

// probeOwner checks whether pid exists. It is a variable so tests can decide
// liveness without real processes.
var probeOwner = func(pid int) error { return syscall.Kill(pid, 0) }

// ownerAlive reports whether pid still names a process. ESRCH is the only
// answer that proves the process is gone, so every other result, including
// EPERM for another user's process, counts as alive. Out-of-range values are
// never probed.
func ownerAlive(pid int) bool {
	if pid <= 0 || pid > model.MaxPID {
		return true
	}
	return !errors.Is(probeOwner(pid), syscall.ESRCH)
}

// pruneOwnerRows removes rows whose writer process has exited, so a dead
// session does not leave a row showing a stale status forever.
func (d *Daemon) pruneOwnerRows() {
	_, _ = d.st.PruneDeadOwners(ownerAlive)
}
