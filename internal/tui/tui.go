// Package tui is shale ui: a full-screen terminal UI over the same app layer
// the commands use. One full-width table at a time, in the manner of k9s.
// Edits collect as pending changes and are written only from the review.
package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/term"
	"github.com/ssimpson89/shale/internal/app"
	"github.com/ssimpson89/shale/internal/galaxy"
	"github.com/ssimpson89/shale/internal/lock"
)

// Options is what Run and New need.
type Options struct {
	Dir      string
	Settings app.Settings
	// Build replaces app.Build (tests). Nil means app.Build.
	Build func(ctx context.Context, ws *app.Workspace, s app.Settings, o app.BuildOptions, done func(*app.BuildOutput)) error
	// Held replaces app.Held, which asks Galaxy and PyPI for newer releases
	// when the UI starts (tests). Nil means app.Held; NoHeld skips it.
	Held   func(ctx context.Context, ws *app.Workspace, s app.Settings, names []string) ([]string, error)
	NoHeld bool
}

// Run opens the UI on the terminal and returns when it quits.
func Run(ctx context.Context, o Options) error {
	m := New(o)
	p := tea.NewProgram(m, tea.WithContext(ctx))
	final, err := p.Run()
	if m.search != nil && m.search.cancel != nil {
		m.search.cancel()
	}
	if fm, ok := final.(*Model); ok && fm.build != nil && fm.build.running {
		// Stop the build and wait for it, so no engine process outlives shale.
		fmt.Fprintln(os.Stderr, "stopping the build…")
		fm.cancel()
		for msg := range fm.build.events {
			if msg.kind == "finish" {
				break
			}
		}
	}
	if errors.Is(err, tea.ErrProgramKilled) && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// Views, in the order : completes them.
var views = []string{"collections", "python", "system", "variants", "problems", "builds"}

// kinds maps a package view to the kind app.Entry takes.
var kinds = map[string]string{"collections": "collection", "python": "python", "system": "system"}

type mode int

const (
	browse    mode = iota
	command        // typing a view name after :
	filter         // typing a filter after /
	searching      // Galaxy keyword search
	adding         // the add screen
	review         // the review screen
	pager          // details, help, full log
)

// Model is the UI state. It is a pointer so Update can change it in place.
type Model struct {
	o      Options
	s      app.Settings
	ws     *app.Workspace // nil when shale.yml cannot be read
	err    error          // why ws is nil, or why shale.lock was refused
	w, h   int
	view   string
	mode   mode
	input  textinput.Model
	pg     viewport.Model
	pgName string // what the pager shows, for the breadcrumb

	cursor, offset, colOff int
	filter                 string
	tbl                    table

	pending   []app.Edit
	preview   *app.Preview
	proposing []app.Edit // what the running propose works out
	fromAdd   bool       // and whether the add screen asked for it
	busy      string     // what is running in the background, "" for nothing
	busySince time.Time  // when busy started, for the elapsed time
	stopBusy  context.CancelFunc
	gen       int    // bumped on reload, so stale results are dropped
	status    string // one line under the table
	failed    bool   // status is an error
	ticking   bool   // a tick loop is running
	jump      string // select this row at the next refresh

	search  *searchState
	add     addState
	held    map[string][]string // name -> lines from app.Held
	looking bool                // app.Held is running

	build      *buildState
	cancel     context.CancelFunc
	quitArmed  bool
	lastBrowse string // the view to go back to from builds
}

// New reads the project in o.Dir and returns the model. A project that cannot
// be read still opens, on the problems view.
func New(o Options) *Model {
	s := o.Settings
	s.Progress = io.Discard // anything written to the terminal would break the screen
	in := textinput.New()
	in.Prompt = ""
	m := &Model{o: o, s: s, w: 80, h: 24, view: "collections", input: in, pg: viewport.New()}
	m.pg.SoftWrap = true
	m.reload()
	if m.ws == nil {
		m.view = "problems"
	}
	m.refresh()
	return m
}

// reload reads shale.yml and shale.lock again and drops pending changes.
func (m *Model) reload() {
	m.gen++
	m.pending, m.preview, m.busy = nil, nil, ""
	m.ws, m.err = nil, nil
	ws, err := app.Read(m.o.Dir)
	if err != nil {
		m.err = err
		return
	}
	m.ws = ws
	if err := lock.Verify(ws.File, ws.Lock); err != nil {
		m.err = err
		ws.Lock = nil // show only the ranges from shale.yml
	}
}

// usable says whether edits and builds can run, and sets the status when not.
func (m *Model) usable() bool {
	switch {
	case m.ws == nil || m.err != nil:
		m.setError("fix the problems first (:problems), then ctrl+r to read the files again")
	case m.busy != "":
		m.setError("wait: " + m.busy)
	default:
		return true
	}
	return false
}

func (m *Model) setError(s string)  { m.status, m.failed = firstLine(s), true }
func (m *Model) setStatus(s string) { m.status, m.failed = s, false }

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
}

// Init starts the lookup of newer releases. It outlives reloads and writes:
// the notes it brings are keyed by name, and a little stale is fine.
func (m *Model) Init() tea.Cmd {
	if m.o.NoHeld || m.ws == nil || m.err != nil || m.looking {
		return nil
	}
	held := m.o.Held
	if held == nil {
		held = app.Held
	}
	dir, s := m.o.Dir, m.s
	m.looking = true
	return func() tea.Msg {
		ws, err := app.Open(dir) // its own copy: a write may change the UI's
		if err != nil {
			return heldMsg{nil, err}
		}
		lines, err := held(context.Background(), ws, s, nil)
		return heldMsg{lines, err}
	}
}

type heldMsg struct {
	lines []string
	err   error
}

type previewMsg struct {
	gen     int
	edits   []app.Edit
	p       *app.Preview
	err     error
	fromAdd bool
}

// propose works out shale.yml and shale.lock with edits in the background.
// Pending changes become edits only when that works.
func (m *Model) propose(edits []app.Edit, fromAdd bool) tea.Cmd {
	if !m.usable() {
		return nil
	}
	if len(edits) == 0 {
		m.pending, m.preview = nil, nil
		m.setStatus("no pending changes")
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.busy, m.busySince, m.stopBusy = "resolving versions", time.Now(), cancel
	m.proposing, m.fromAdd = edits, fromAdd
	ws, s, gen := m.ws, m.s, m.gen
	return tea.Batch(func() tea.Msg {
		defer cancel()
		p, err := app.Prepare(ctx, ws, s, edits)
		return previewMsg{gen, edits, p, err, fromAdd}
	}, m.startTick())
}

// startTick starts the once-a-second redraw that keeps elapsed times moving,
// unless it is already running.
func (m *Model) startTick() tea.Cmd {
	if m.ticking {
		return nil
	}
	m.ticking = true
	return tick()
}

// Update handles one message.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	cmd := m.update(msg)
	m.refresh()
	return m, cmd
}

func (m *Model) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		m.sizePager()
	case searchMsg:
		if m.search != nil && msg.state == m.search {
			m.search.cancel = nil
			m.search.names = msg.names
			if msg.err != nil {
				m.search.note = firstLine(msg.err.Error())
			} else if len(msg.names) == 0 {
				m.search.note = "No matches. Try another keyword."
			} else {
				m.search.note = ""
			}
		}
	case heldMsg:
		m.looking = false
		if msg.err != nil {
			m.setError("could not look for newer releases: " + msg.err.Error())
			return nil
		}
		m.held = parseHeld(m.ws, msg.lines)
	case previewMsg:
		if msg.gen != m.gen {
			return nil
		}
		m.busy, m.stopBusy = "", nil
		if msg.fromAdd && m.mode != adding {
			m.setStatus("add cancelled") // esc while it resolved
			return nil
		}
		if msg.err != nil {
			if msg.fromAdd {
				m.add.err = msg.err.Error()
				return nil
			}
			m.showError(msg.err)
			return nil
		}
		m.pending, m.preview = msg.edits, msg.p
		if msg.fromAdd {
			m.mode = browse
			m.jump = msg.edits[len(msg.edits)-1].Entry.Name
		}
		m.setStatus(plural(len(m.pending), "pending change") + "; r to review and write")
		if m.files() == 0 {
			m.setStatus(plural(len(m.pending), "pending change") + ", but shale.yml and shale.lock would stay as they are")
		}
	case buildMsg:
		return m.onBuild(msg)
	case tickMsg:
		if m.busy != "" || (m.build != nil && m.build.running) {
			return tick()
		}
		m.ticking = false
	case tea.KeyPressMsg:
		return m.key(msg)
	}
	if m.mode == pager {
		var cmd tea.Cmd
		m.pg, cmd = m.pg.Update(msg)
		return cmd
	}
	return nil
}

// showError puts a one-line error in the status line, or a longer one in the
// pager.
func (m *Model) showError(err error) {
	if s := err.Error(); strings.Contains(strings.TrimSpace(s), "\n") {
		m.openPager("error", s)
		return
	}
	m.setError(err.Error())
}

func (m *Model) key(k tea.KeyPressMsg) tea.Cmd {
	key := k.String()
	if key == "ctrl+c" {
		return tea.Quit
	}
	if key != "q" {
		m.quitArmed = false
	}
	switch m.mode {
	case command, filter:
		return m.keyInput(k)
	case searching:
		return m.keySearch(k)
	case adding:
		return m.keyAdd(k)
	case review:
		return m.keyReview(k)
	case pager:
		switch key {
		case "esc", "q", "enter":
			m.mode = browse
			return nil
		case "g", "home":
			m.pg.GotoTop()
			return nil
		case "G", "end":
			m.pg.GotoBottom()
			return nil
		}
		var cmd tea.Cmd
		m.pg, cmd = m.pg.Update(k)
		return cmd
	}
	if m.view == "builds" {
		if cmd, ok := m.keyBuild(key); ok {
			return cmd
		}
	}
	m.status = ""
	switch key {
	case "q":
		return m.quit()
	case "tab", "shift+tab":
		step := 1
		if key == "shift+tab" {
			step = -1
		}
		m.switchView(views[(slices.Index(views, m.view)+step+len(views))%len(views)])
	case ":":
		m.startInput(command, "")
	case "/":
		m.startInput(filter, m.filter)
	case "?":
		m.openPager("keys", helpText)
	case "esc":
		m.filter = ""
	case "up", "k":
		m.cursor--
	case "down", "j":
		m.cursor++
	case "pgup", "ctrl+b":
		m.cursor -= m.bodyHeight()
	case "pgdown", "ctrl+f", "space":
		m.cursor += m.bodyHeight()
	case "home", "g":
		m.cursor = 0
	case "end", "G":
		m.cursor = len(m.tbl.rows)
	case "left", "h":
		m.colOff--
	case "right", "l":
		m.colOff++
	case "ctrl+r":
		if len(m.pending) > 0 {
			m.setError("press r to write or discard edits before reloading")
			return nil
		}
		if m.busy != "" {
			m.setError("wait: " + m.busy)
			return nil
		}
		m.reload()
		m.setStatus("read shale.yml and shale.lock again")
		return m.Init()
	case "enter":
		m.details()
	case "a":
		return m.startAdd("")
	case "e":
		return m.startRange()
	case "s":
		m.startSearch()
	case "x":
		return m.remove()
	case "u":
		return m.updateOne()
	case "U":
		return m.toggleUpdate("*")
	case "r":
		if len(m.pending) == 0 {
			m.setStatus("no pending changes")
			return nil
		}
		if m.busy != "" {
			m.setError("wait: " + m.busy)
			return nil
		}
		m.mode = review
		m.openReview()
	case "b":
		return m.startBuild()
	}
	return nil
}

// quit leaves, but asks for a second q when that would lose pending changes
// or stop a build.
func (m *Model) quit() tea.Cmd {
	why := ""
	switch {
	case m.build != nil && m.build.running:
		why = "a build is running"
	case len(m.pending) > 0:
		why = fmt.Sprintf("%d pending changes are not written", len(m.pending))
	}
	if why == "" || m.quitArmed {
		return tea.Quit
	}
	m.quitArmed = true
	m.setError(why + "; press q again to quit anyway")
	return nil
}

func (m *Model) startInput(md mode, value string) {
	m.mode = md
	m.input.SetValue(value)
	m.input.CursorEnd()
	m.input.Focus()
}

func (m *Model) keyInput(k tea.KeyPressMsg) tea.Cmd {
	switch k.String() {
	case "esc":
		if m.mode == filter {
			m.filter = ""
		}
		m.mode = browse
		return nil
	case "enter":
		v := strings.TrimSpace(m.input.Value())
		if m.mode == filter {
			m.filter, m.mode = v, browse
			return nil
		}
		m.mode = browse
		if v == "q" || v == "quit" {
			return m.quit()
		}
		if name := matchView(v); name != "" {
			m.switchView(name)
		} else if v != "" {
			m.setError(fmt.Sprintf("no view %q (views: %s)", v, strings.Join(views, ", ")))
		}
		return nil
	case "tab":
		if name := matchView(m.input.Value()); m.mode == command && name != "" {
			m.input.SetValue(name)
			m.input.CursorEnd()
		}
		return nil
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(k)
	if m.mode == filter {
		m.filter = m.input.Value()
		m.cursor = 0
	}
	return cmd
}

// matchView is the view whose name starts with s, when only one does.
func matchView(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return ""
	}
	var found []string
	for _, v := range views {
		if v == s {
			return v
		}
		if strings.HasPrefix(v, s) {
			found = append(found, v)
		}
	}
	if len(found) == 1 {
		return found[0]
	}
	return ""
}

func (m *Model) switchView(name string) {
	if name == m.view {
		return
	}
	if m.view != "builds" {
		m.lastBrowse = m.view
	}
	m.view, m.cursor, m.offset, m.colOff, m.filter = name, 0, 0, 0, ""
}

// selected is the name in the selected row, or "".
func (m *Model) selected() string {
	if m.cursor < 0 || m.cursor >= len(m.tbl.rows) {
		return ""
	}
	return m.tbl.rows[m.cursor].key
}

func (m *Model) hasEdit(op, name string) bool {
	return slices.ContainsFunc(m.pending, func(e app.Edit) bool { return e.Op == op && e.Entry.Name == name })
}

// remove adds a removal of the selected entry to the pending changes, or
// takes back a pending add or remove of it.
func (m *Model) remove() tea.Cmd {
	kind, name := kinds[m.view], m.selected()
	if kind == "" || name == "" {
		m.setError("x removes a collection, Python package or system package")
		return nil
	}
	if undone, ok := m.without(kind, name); ok {
		return m.propose(undone, false)
	}
	if m.tbl.rows[m.cursor].dep {
		m.setError(name + " is a dependency, not in shale.yml; enter shows what pulls it in")
		return nil
	}
	return m.propose(append(slices.Clone(m.pending), app.Edit{Op: "remove", Entry: app.Entry{Kind: kind, Name: name}}), false)
}

// without is the pending list less the edits of name of kind, and
// whether there were any.
func (m *Model) without(kind, name string) ([]app.Edit, bool) {
	out := slices.DeleteFunc(slices.Clone(m.pending), func(e app.Edit) bool {
		return (e.Op == "add" || e.Op == "remove" || e.Op == "range") && e.Entry.Kind == kind && e.Entry.Name == name
	})
	return out, len(out) < len(m.pending)
}

func (m *Model) updateOne() tea.Cmd {
	name := m.selected()
	switch {
	case m.view == "system":
		m.setError("system packages have no versions to update; U refreshes everything, rpm errata included")
		return nil
	case kinds[m.view] == "" || name == "":
		m.setError("u updates the selected collection or Python package; U updates everything")
		return nil
	}
	return m.toggleUpdate(name)
}

// toggleUpdate adds an update of name ("*" for everything) to the pending
// changes, or takes a pending one back.
func (m *Model) toggleUpdate(name string) tea.Cmd {
	if m.hasEdit("update", name) {
		return m.propose(slices.DeleteFunc(slices.Clone(m.pending), func(e app.Edit) bool { return e.Op == "update" && e.Entry.Name == name }), false)
	}
	return m.propose(append(slices.Clone(m.pending), app.Edit{Op: "update", Entry: app.Entry{Name: name}}), false)
}

// details opens what the selected row is and why it is there.
func (m *Model) details() {
	name := m.selected()
	if m.view == "problems" {
		switch {
		case name == "error" && m.err != nil:
			m.openPager("problems", m.err.Error())
		case name != "":
			m.openPager("problems", strings.Join(m.tbl.rows[m.cursor].cells, "\n"))
		}
		return
	}
	if name == "" || m.ws == nil {
		return
	}
	var b strings.Builder
	switch m.view {
	case "variants":
		o, err := app.Show(m.ws, name)
		if err != nil {
			m.showError(err)
			return
		}
		writeTable(&b, o.Variants)
		b.WriteString("\n")
		writeTable(&b, o.Packages)
	default:
		fmt.Fprintf(&b, "%s\n\n", name)
		lines, err := app.Sources(m.ws, name, "")
		if err != nil {
			fmt.Fprintf(&b, "%v\n", err)
		}
		t := app.Table{Columns: []string{"VARIANT", "VERSION", "WHY"}}
		for _, l := range lines {
			t.Rows = append(t.Rows, []string{l.Variant, dash(l.Version), l.Source})
		}
		if len(t.Rows) > 0 {
			writeTable(&b, t)
		}
		if h := m.held[name]; len(h) > 0 {
			b.WriteString("\nNewer releases shale.yml keeps out:\n")
			for _, l := range h {
				b.WriteString("  " + l + "\n")
			}
		}
		if kinds[m.view] != "system" {
			b.WriteString("\nPress e to edit a declared version range.\n")
		}
	}
	m.openPager("details › "+name, b.String())
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func (m *Model) openPager(name, text string) {
	m.mode, m.pgName = pager, name
	m.sizePager()
	m.pg.SetContent(text)
	m.pg.GotoTop()
}

func (m *Model) sizePager() {
	m.pg.SetWidth(m.w)
	m.pg.SetHeight(max(1, m.h-4))
}

// parseHeld files app.Held lines by name. With several variants a line starts
// with "<variant>: ", which stays in the note.
func parseHeld(ws *app.Workspace, lines []string) map[string][]string {
	out := map[string][]string{}
	for _, l := range lines {
		rest := l
		if v, after, ok := strings.Cut(l, ": "); ok && ws != nil && slices.Contains(ws.File.VariantNames(), v) {
			rest = after
			name, note, _ := strings.Cut(rest, " ")
			out[name] = append(out[name], v+": "+note)
			continue
		}
		name, note, _ := strings.Cut(rest, " ")
		out[name] = append(out[name], note)
	}
	return out
}

// checkName says early whether a name can be added as kind.
func checkName(kind, name string) error {
	if name == "" {
		return errors.New("type a name")
	}
	if strings.ContainsAny(name, " \t") {
		return fmt.Errorf("invalid name %q", name)
	}
	if kind == "collection" {
		return galaxy.CheckName(name)
	}
	return nil
}

// IsTerminal reports whether f is a terminal, for shale ui to refuse a pipe.
func IsTerminal(f *os.File) bool { return term.IsTerminal(f.Fd()) }
