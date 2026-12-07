// Package model holds the types shared by every sideline component: the
// on-disk task state, the binding of a task to a tmux target, and the line
// protocol spoken between clients and the daemon.
//
// This package has no dependencies outside the standard library. Every other
// package in sideline may import it; it imports none of them.
package model

// StateVersion is bumped only when an older reader would misread the file.
// Readers ignore unknown fields, so additive changes do not need a bump.
const StateVersion = 1

// DefaultStatus is applied to a declared task that has no state row yet.
const DefaultStatus = "todo"

// State is the whole on-disk document. The daemon is its only writer.
type State struct {
	Version   int    `json:"version"`
	UpdatedTS int64  `json:"updated_ts"`
	Tasks     []Task `json:"tasks"`
	// ReloadSeq is bumped by an explicit `sideline reload`. Renderers watch
	// the state file, so this is how a forced config reload reaches them
	// even when sidebar.auto_reload is off.
	ReloadSeq int64 `json:"reload_seq,omitempty"`
}

// Task is one row in the sidebar. A task is not an agent: it exists because a
// person or a tool put it there, and it may or may not point at a tmux pane.
type Task struct {
	ID         string            `json:"id"`
	Title      string            `json:"title"`
	Group      string            `json:"group,omitempty"`
	Status     string            `json:"status,omitempty"`
	StatusTS   int64             `json:"status_ts,omitempty"`
	ActivityTS int64             `json:"activity_ts,omitempty"`
	Bind       *Binding          `json:"bind,omitempty"`
	Note       string            `json:"note,omitempty"`
	Meta       map[string]string `json:"meta,omitempty"`
	// Owner is who maintains the row. Empty means a person or an agent wrote
	// it and nobody else may remove it. OwnerShell marks a row the daemon
	// keeps for a bare pane, which is deleted when the pane goes away or when
	// a real writer claims the pane.
	Owner string `json:"owner,omitempty"`
	// OwnerPID is the process that maintains the row. The daemon removes
	// the row once that process no longer exists.
	OwnerPID int `json:"owner_pid,omitempty"`
}

// OwnerShell marks a row the daemon created for a pane with no writer.
const OwnerShell = "shell"

// MaxPID is the largest process id a pid_t holds. A persisted value above it
// cannot name a process and is never probed.
const MaxPID = 1<<31 - 1

// OwnerDead reports whether the row's owner process is gone according to
// alive. A row with no owner pid, a shell row, or an out-of-range persisted
// pid is never treated as dead.
func (t Task) OwnerDead(alive func(int) bool) bool {
	if t.OwnerPID <= 0 || t.Owner == OwnerShell || t.OwnerPID > MaxPID {
		return false
	}
	return !alive(t.OwnerPID)
}

// Binding kinds.
const (
	BindPane     = "pane"
	BindWindow   = "window"
	BindExternal = "external"
)

// Binding points a task at something a human can jump to. All fields are
// optional: a binding with an empty value renders but does not navigate.
type Binding struct {
	// Kind is one of BindPane, BindWindow, BindExternal.
	Kind string `json:"kind"`
	// PaneID is a tmux pane id such as "%12".
	PaneID string `json:"pane_id,omitempty"`
	// Boot is the tmux server start time the pane id belongs to. Pane ids
	// are reused across server lifetimes, so a binding whose boot no longer
	// matches the live server points at a different pane and is dropped.
	Boot string `json:"boot,omitempty"`
	// Window is "session:window_index".
	Window string `json:"window,omitempty"`
	// Target is a URL or command for BindExternal.
	Target string `json:"target,omitempty"`
}

// Request is one line of JSON sent to the daemon.
type Request struct {
	// Op is one of: set, clear, list, reload, shutdown, status, ping.
	Op string `json:"op"`
	// Task is the full task to write for set. When set, it replaces the row
	// with the same ID.
	Task *Task `json:"task,omitempty"`
	// ID selects the row for clear.
	ID string `json:"id,omitempty"`
	// Fields patches named fields on the row with ID for set when Task is nil.
	// Recognised keys: title, status, group, note, bind_pane, bind_window,
	// bind_external, owner_pid.
	Fields map[string]string `json:"fields,omitempty"`
}

// Response is one line of JSON returned by the daemon.
type Response struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	State *State `json:"state,omitempty"`
	Info  *Info  `json:"info,omitempty"`
}

// Info is what the daemon reports about itself for `sideline status`.
type Info struct {
	Running    bool   `json:"running"`
	Version    string `json:"version"`
	PID        int    `json:"pid"`
	UptimeS    int64  `json:"uptime_s"`
	ConfigPath string `json:"config_path"`
	StatePath  string `json:"state_path"`
	TmuxSocket string `json:"tmux_socket,omitempty"`
	Enabled    bool   `json:"enabled"`
	Tasks      int    `json:"tasks"`
	Panes      int    `json:"panes"`
}

// Request op names.
const (
	OpSet      = "set"
	OpClear    = "clear"
	OpList     = "list"
	OpReload   = "reload"
	OpShutdown = "shutdown"
	OpStatus   = "status"
	// OpPoke asks the daemon to reconcile now instead of on its next tick.
	OpPoke = "poke"
	OpPing = "ping"
)

// Find returns the index of the task with id, or -1.
func (s *State) Find(id string) int {
	for i := range s.Tasks {
		if s.Tasks[i].ID == id {
			return i
		}
	}
	return -1
}
