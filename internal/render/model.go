package render

import (
	"os"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/AlienResidents/sideline/internal/config"
	"github.com/AlienResidents/sideline/internal/model"
	"github.com/AlienResidents/sideline/internal/store"
	"github.com/AlienResidents/sideline/internal/theme"
	"github.com/AlienResidents/sideline/internal/tmux"
	"github.com/charmbracelet/bubbletea"
)

// pruneBinds clears pane bindings that belong to a different tmux server
// lifetime. Pane ids are reused after a restart, so a stale id can otherwise
// send the cursor to an unrelated pane.
func (m *Model) pruneBinds(st *model.State) {
	if st == nil || m.boot == "" {
		return
	}
	for i := range st.Tasks {
		b := st.Tasks[i].Bind
		if b != nil && b.Kind == model.BindPane && b.Boot != "" && b.Boot != m.boot {
			st.Tasks[i].Bind = nil
		}
	}
}

// reloadConfig re-reads the config when the file changed and auto_reload is
// on, or unconditionally when force is set. A broken edit keeps the previous
// config so a half-written file does not blank the pane.
func (m *Model) reloadConfig(force bool) {
	if m.cfgPath == "" {
		return
	}
	if !force && !m.cfg.AutoReloadOn() {
		return
	}
	fi, err := os.Stat(m.cfgPath)
	if err != nil || (!force && fi.ModTime().Equal(m.cfgMod)) {
		return
	}
	cfg, err := config.Load(m.cfgPath)
	if err != nil {
		return
	}
	m.cfg = cfg
	m.pal = palette(cfg)
	m.cfgMod = fi.ModTime()
}

// tickMsg drives the one-second refresh: elapsed stamps age, panes and state
// reload, and the frame is redrawn.
type tickMsg struct{}

// spinnerTickMsg drives the 100ms braille spinner animation when any task is working.
type spinnerTickMsg struct{}

// stateMsg carries one state snapshot from the file watch.
type stateMsg struct {
	state *model.State
}

// Model is the interactive sidebar. It is read-only over the state file: it
// watches and reloads, it never writes.
// tmuxClient is the part of the tmux wrapper the renderer needs. It is an
// interface so key and mouse handling can be tested without a live server.
type tmuxClient interface {
	ListPanes() ([]tmux.Pane, error)
	SelectPane(paneID string) error
	SelectWindow(target string) error
}

type Model struct {
	cfg    *config.Config
	pal    theme.Palette
	client tmuxClient

	state *model.State
	panes []tmux.Pane

	stateCh   <-chan *model.State
	stopWatch func()

	width, height int
	selected      string
	// lineIDs maps a screen line of the last frame to the task row that owns
	// it, so a click can be resolved to a row. "" means no row.
	lineIDs []string
	// userMoved records that a key moved the cursor. Until then the cursor
	// follows the live window, so the band and the bar agree on one row.
	userMoved bool
	layout    string
	filter    string
	filtering bool
	now       int64

	// cfgPath and cfgMod let a theme edit repaint without restarting the
	// pane: the config is re-read when the file's mtime moves.
	cfgPath string
	cfgMod  time.Time
	// boot is the tmux server start time this renderer is attached to. A
	// pane binding recorded against another server lifetime is dropped.
	boot string

	// reloadSeq mirrors State.ReloadSeq. A run of `sideline reload` bumps it,
	// which is how an explicit reload reaches a renderer that has auto_reload
	// switched off.
	reloadSeq int64

	spinnerFrame   int
	spinnerRunning bool
}

// NewModel builds the interactive model and starts the state watch. It never
// fails: a missing or unreadable state file renders as an empty roster.
func NewModel(o Options) tea.Model {
	cfg := o.Config
	if cfg == nil {
		cfg = config.Default()
	}
	p, _ := config.Path()
	// The pane may belong to a tmux server other than the default one; the
	// daemon passes its socket through the pane environment.
	client := tmux.Client{Socket: os.Getenv("SIDELINE_TMUX_SOCKET")}
	m := &Model{
		cfg:     cfg,
		pal:     palette(cfg),
		client:  client,
		boot:    client.ServerStart(),
		width:   o.Width,
		height:  o.Height,
		layout:  o.layout(cfg),
		filter:  o.Filter,
		now:     time.Now().Unix(),
		cfgPath: p,
	}
	if fi, err := os.Stat(p); err == nil {
		m.cfgMod = fi.ModTime()
	}
	if st, err := store.Load(store.StateFile()); err == nil {
		m.pruneBinds(st)
		m.reloadSeq = st.ReloadSeq
		m.state = st
	}
	if ch, stop, err := store.Watch(store.StateFile()); err == nil {
		m.stateCh, m.stopWatch = ch, stop
	}
	m.ensureSelection()
	return m
}

// Init starts the tick and the state wait.
func (m *Model) Init() tea.Cmd {
	cmds := []tea.Cmd{m.tick(), waitForState(m.stateCh)}
	if m.hasWorking() {
		m.spinnerRunning = true
		cmds = append(cmds, m.spinnerTick())
	}
	return tea.Batch(cmds...)
}

func (m *Model) tick() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return tickMsg{} })
}

func (m *Model) spinnerTick() tea.Cmd {
	return tea.Tick(100*time.Millisecond, func(time.Time) tea.Msg { return spinnerTickMsg{} })
}

func (m *Model) hasWorking() bool {
	if m.state == nil {
		return false
	}
	for _, t := range m.state.Tasks {
		if t.Status == "working" {
			return true
		}
	}
	return false
}

// waitForState turns the next state watch value into a message. A closed
// channel yields a nil message: the model keeps the last state rather than
// exiting, so a stopped watch does not kill the sidebar.
func waitForState(ch <-chan *model.State) tea.Cmd {
	return func() tea.Msg {
		if ch == nil {
			return nil
		}
		st, ok := <-ch
		if !ok {
			return nil
		}
		return stateMsg{st}
	}
}

// Update refreshes the frame on ticks, window sizes and state changes, and
// routes keys to the roster navigation and filter.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil
	case tickMsg:
		m.now = time.Now().Unix()
		// A failed pane list keeps the last one: panes disappear transiently
		// while windows are closing.
		if panes, err := m.client.ListPanes(); err == nil {
			m.panes = panes
		}
		m.reloadConfig(false)
		m.ensureSelection()
		// The state watch is re-armed from stateMsg, never from the tick:
		// arming again here would leave one blocked reader per second.
		return m, m.tick()
	case spinnerTickMsg:
		if !m.hasWorking() {
			m.spinnerRunning = false
			return m, nil
		}
		m.spinnerFrame++
		return m, m.spinnerTick()
	case stateMsg:
		m.pruneBinds(msg.state)
		if msg.state != nil && msg.state.ReloadSeq != m.reloadSeq {
			// An explicit reload applies even when auto_reload is off.
			m.reloadSeq = msg.state.ReloadSeq
			m.reloadConfig(true)
		}
		m.state = msg.state
		m.ensureSelection()
		cmds := []tea.Cmd{waitForState(m.stateCh)}
		if m.hasWorking() && !m.spinnerRunning {
			m.spinnerRunning = true
			cmds = append(cmds, m.spinnerTick())
		}
		return m, tea.Batch(cmds...)
	case tea.KeyMsg:
		return m.handleKey(msg)
	case tea.MouseMsg:
		return m.handleMouse(msg)
	}
	return m, nil
}

// handleKey applies one keypress. Keys that do not apply are ignored.
func (m *Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		return m, tea.Quit
	case "esc":
		m.filter = ""
		m.filtering = false
	case "/":
		m.filtering = true
	case "enter":
		if m.filtering {
			m.filtering = false
		} else {
			m.jump()
		}
	case "up", "k":
		m.userMoved = true
		m.move(-1)
	case "down", "j":
		m.userMoved = true
		m.move(1)
	case "g":
		m.userMoved = true
		m.moveToFirst()
	case "G":
		m.userMoved = true
		m.moveToLast()
	case "v":
		// Toggle between the two vertical layouts.
		if m.layout == "compact" {
			m.layout = "tiles"
		} else {
			m.layout = "compact"
		}
	case "backspace":
		if m.filtering && m.filter != "" {
			_, size := utf8.DecodeLastRuneInString(m.filter)
			m.filter = m.filter[:len(m.filter)-size]
		}
	default:
		if m.filtering && len(msg.Runes) > 0 {
			m.filter += string(msg.Runes)
		}
	}
	return m, nil
}

// rows is the filtered, sorted roster the navigation moves through.
func (m *Model) rows() []row {
	return roster(m.cfg, m.state, m.panes, m.filter)
}

// visibleIDs is the id sequence of the visible roster.
func (m *Model) visibleIDs() []string {
	rows := m.rows()
	ids := make([]string, len(rows))
	for i := range rows {
		ids[i] = rows[i].id
	}
	return ids
}

// move shifts the selection by delta rows, clamped at the ends.
func (m *Model) move(delta int) {
	ids := m.visibleIDs()
	if len(ids) == 0 {
		return
	}
	i := 0
	for j, id := range ids {
		if id == m.selected {
			i = j
			break
		}
	}
	i += delta
	if i < 0 {
		i = 0
	}
	if i >= len(ids) {
		i = len(ids) - 1
	}
	m.selected = ids[i]
}

// ensureSelection keeps the cursor on a real row: the first row at startup,
// and the first row again when the selected task disappears after a state
// change. Without this, Enter and the movement keys do nothing until the user
// happens to press one.
func (m *Model) ensureSelection() {
	ids := m.visibleIDs()
	if len(ids) == 0 {
		m.selected = ""
		return
	}
	if m.userMoved {
		for _, id := range ids {
			if id == m.selected {
				return
			}
		}
	} else {
		// Following the live window keeps one row highlighted instead of
		// the cursor and the current-window marker disagreeing.
		for _, r := range m.rows() {
			if isCurrentRow(r) {
				m.selected = r.id
				return
			}
		}
	}
	m.selected = ids[0]
}

func (m *Model) moveToFirst() {
	if ids := m.visibleIDs(); len(ids) > 0 {
		m.selected = ids[0]
	}
}

func (m *Model) moveToLast() {
	if ids := m.visibleIDs(); len(ids) > 0 {
		m.selected = ids[len(ids)-1]
	}
}

// handleMouse turns a left click into a selection and a jump. Other buttons,
// motion and releases are ignored: the roster has no drag or hover behaviour.
func (m *Model) handleMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	if msg.Action != tea.MouseActionPress || msg.Button != tea.MouseButtonLeft {
		return m, nil
	}
	if msg.Y < 0 || msg.Y >= len(m.lineIDs) {
		return m, nil
	}
	id := m.lineIDs[msg.Y]
	if id == "" {
		return m, nil
	}
	m.selected = id
	m.userMoved = true
	m.jump()
	return m, nil
}

// paneWindowTarget names the window a bound pane lives in. The resolved pane
// knows its session and window; without it the pane id is still a valid tmux
// target for the window that contains it.
func paneWindowTarget(r row) string {
	if r.pane != nil {
		return r.pane.Session + ":" + strconv.Itoa(r.pane.WindowIndex)
	}
	if r.bind != nil {
		return r.bind.PaneID
	}
	return ""
}

// jump focuses whatever the selected task is bound to. Errors are races with
// a closing pane or window, so they are ignored.
func (m *Model) jump() {
	for _, r := range m.rows() {
		if r.id != m.selected || r.bind == nil {
			continue
		}
		switch r.bind.Kind {
		case model.BindPane:
			// select-pane only activates a pane inside its own window: from
			// another window it succeeds and changes nothing visible. The
			// window has to be selected first.
			_ = m.client.SelectWindow(paneWindowTarget(r))
			_ = m.client.SelectPane(r.bind.PaneID)
		case model.BindWindow:
			_ = m.client.SelectWindow(r.bind.Window)
		}
		return
	}
}

// SelectedID is the task id under the cursor.
func (m *Model) SelectedID() string {
	return m.selected
}

// View renders the current frame.
func (m *Model) View() string {
	text, ids := FrameWithMap(Options{
		Config:       m.cfg,
		State:        m.state,
		Panes:        m.panes,
		Width:        m.width,
		Height:       m.height,
		Selected:     m.selected,
		Filter:       m.filter,
		Layout:       m.layout,
		SpinnerFrame: m.spinnerFrame,
	})
	m.lineIDs = ids
	return text
}
