package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/ssimpson89/shale/internal/app"
	"github.com/ssimpson89/shale/internal/lock"
)

// step is one line of the build screen: updating shale.lock, or building and
// testing one variant.
type step struct {
	name       string
	state      string // pending, running, ok, failed, tests failed, stopped
	start, end time.Time
	log        []string
}

type buildState struct {
	title    string
	steps    []step
	cursor   int
	running  bool
	follow   bool // the cursor follows the running step
	err      error
	events   chan buildMsg
	platform string
}

// buildMsg is one event from the build goroutine.
type buildMsg struct {
	kind string // start, line, done, finish
	step int
	text string
	out  *app.BuildOutput
	err  error
}

type tickMsg struct{}

func tick() tea.Cmd { return tea.Tick(time.Second, func(time.Time) tea.Msg { return tickMsg{} }) }

const maxLog = 5000 // lines kept per step

// startBuild builds every variant for this machine's platform, with the image
// tests, the way shale build does with no arguments.
func (m *Model) startBuild() tea.Cmd {
	if m.build != nil && m.build.running {
		m.switchView("builds")
		return nil
	}
	if !m.usable() {
		return nil
	}
	if len(m.pending) > 0 {
		m.mode = review
		m.openReview()
		m.setStatus("write or discard edits, then press b to build")
		return nil
	}
	opts := app.BuildOptions{Test: true}
	if err := opts.Check(m.ws); err != nil {
		m.openPager("build", err.Error())
		return nil
	}
	variants, platform, _ := opts.Plan(m.ws)
	unlock, err := m.ws.Exclusive()
	if err != nil {
		m.showError(err)
		return nil
	}
	m.switchView("builds")
	b := &buildState{
		title:    strings.Join(variants, ", ") + " · " + platform,
		running:  true,
		follow:   true,
		events:   make(chan buildMsg, 256),
		platform: platform,
	}
	stale := len(lock.Stale(m.ws.File, m.ws.Lock)) > 0
	if stale {
		b.steps = append(b.steps, step{name: "update shale.lock", state: "pending"})
	}
	for _, v := range variants {
		b.steps = append(b.steps, step{name: "build " + v, state: "pending"})
	}
	m.build = b
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	run := m.o.Build
	if run == nil {
		run = app.Build
	}
	s, dir := m.s, m.o.Dir
	go func() {
		defer close(b.events) // so a reader whose finish another took still ends
		defer unlock()
		defer cancel()
		b.events <- buildMsg{kind: "finish", err: runBuild(ctx, dir, s, opts, stale, run, b.events)}
	}()
	return tea.Batch(m.listen(), m.startTick())
}

// runBuild updates shale.lock when needed and builds, sending events. It
// opens its own workspace, so the UI's is never changed under it.
func runBuild(ctx context.Context, dir string, s app.Settings, opts app.BuildOptions, stale bool,
	run func(context.Context, *app.Workspace, app.Settings, app.BuildOptions, func(*app.BuildOutput)) error, ch chan<- buildMsg) error {
	w := &lineWriter{ch: ch}
	defer w.flush()
	s.Progress = w
	ws, err := app.Open(dir)
	if err != nil {
		return err
	}
	if stale {
		w.begin(0)
		res, err := app.RefreshLock(ctx, ws, s, s.CI)
		if err != nil {
			return err
		}
		if res != nil {
			for _, l := range res.Summary {
				w.Write([]byte(l + "\n"))
			}
		}
		w.flush()
		ch <- buildMsg{kind: "done", step: 0}
	}
	first := 0
	if stale {
		first = 1
	}
	w.begin(first)
	return run(ctx, ws, s, opts, func(out *app.BuildOutput) {
		w.flush()
		ch <- buildMsg{kind: "done", step: w.step(), out: out}
		w.begin(w.step() + 1)
	})
}

// lineWriter turns progress output into one event per line, for the step
// running now. A carriage return ends a line too.
type lineWriter struct {
	mu  sync.Mutex
	ch  chan<- buildMsg
	cur int
	buf bytes.Buffer
}

func (w *lineWriter) begin(i int) {
	w.mu.Lock()
	w.cur = i
	w.mu.Unlock()
	w.ch <- buildMsg{kind: "start", step: i}
}

func (w *lineWriter) step() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cur
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(p)
	for {
		i := bytes.IndexAny(w.buf.Bytes(), "\r\n")
		if i < 0 {
			break
		}
		line := string(w.buf.Next(i + 1)[:i])
		if strings.TrimSpace(line) != "" {
			w.ch <- buildMsg{kind: "line", step: w.cur, text: line}
		}
	}
	return len(p), nil
}

func (w *lineWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if s := strings.TrimSpace(w.buf.String()); s != "" {
		w.ch <- buildMsg{kind: "line", step: w.cur, text: s}
	}
	w.buf.Reset()
}

func (m *Model) listen() tea.Cmd {
	ch := m.build.events
	return func() tea.Msg {
		if msg, ok := <-ch; ok {
			return msg
		}
		return nil
	}
}

func (m *Model) onBuild(msg buildMsg) tea.Cmd {
	b := m.build
	if b == nil {
		return nil
	}
	in := func(i int) *step {
		if i >= 0 && i < len(b.steps) {
			return &b.steps[i]
		}
		return nil
	}
	switch msg.kind {
	case "start":
		if st := in(msg.step); st != nil {
			st.state, st.start = "running", time.Now()
			if b.follow {
				b.cursor = msg.step
			}
		}
	case "line":
		if st := in(msg.step); st != nil {
			st.log = append(st.log, msg.text)
			if len(st.log) > maxLog {
				st.log = st.log[len(st.log)-maxLog:]
			}
		}
	case "done":
		if st := in(msg.step); st != nil {
			st.state, st.end = "ok", time.Now()
			if msg.out != nil {
				st.log = append(st.log, "built "+msg.out.Tag+" ("+msg.out.ImageID+")")
				for _, c := range msg.out.Checks {
					if c.OK {
						st.log = append(st.log, "ok    "+c.Name)
					} else {
						st.log = append(st.log, "fail  "+c.Name+": "+c.Detail)
					}
				}
				if msg.out.ChecksFailed() {
					st.state = "tests failed"
				}
			}
		}
	case "finish":
		b.running, b.err = false, msg.err
		m.cancel = nil
		state := "failed"
		if errors.Is(msg.err, context.Canceled) {
			state = "stopped"
		}
		for i := range b.steps {
			if st := &b.steps[i]; st.state == "running" {
				st.end = time.Now()
				if msg.err != nil {
					st.state = state
					st.log = append(st.log, "error: "+msg.err.Error())
				} else {
					st.state = "ok"
				}
			}
		}
		if msg.err != nil && !errors.Is(msg.err, context.Canceled) && in(0) != nil && b.steps[0].state == "pending" {
			b.steps[0].log = append(b.steps[0].log, "error: "+msg.err.Error())
			b.steps[0].state = "failed"
		}
		for i := range b.steps {
			if b.steps[i].state == "pending" {
				b.steps[i].state = "not run"
			}
		}
		cmd := m.reread()
		var failed []string
		for i := len(b.steps) - 1; i >= 0; i-- {
			st := b.steps[i]
			if st.state == "failed" || st.state == "tests failed" {
				if b.follow {
					b.cursor = i // show the first failure's log
				}
				if st.state == "tests failed" {
					failed = append([]string{strings.TrimPrefix(st.name, "build ")}, failed...)
				}
			}
		}
		switch {
		case msg.err == nil && len(failed) > 0:
			m.setError("built, but the image tests failed for " + strings.Join(failed, ", "))
		case msg.err == nil:
			m.setStatus("build finished")
		case errors.Is(msg.err, context.Canceled):
			m.setStatus("build stopped")
		default:
			m.setError("build failed: " + msg.err.Error())
		}
		return cmd
	}
	return m.listen()
}

// reread reads shale.yml and shale.lock again after a build, which may have
// written shale.lock, and works the pending changes out again against them:
// a preview of the old files could not be written.
func (m *Model) reread() tea.Cmd {
	if m.mode == review {
		m.mode = browse // the diff is about to change
	}
	edits, fromAdd := m.pending, false
	if m.busy != "" {
		if m.stopBusy != nil {
			m.stopBusy()
		}
		if !m.fromAdd || m.mode == adding { // else esc cancelled that add
			edits, fromAdd = m.proposing, m.fromAdd
		}
	}
	m.reload()
	if len(edits) == 0 {
		return nil
	}
	return m.propose(edits, fromAdd)
}

// keyBuild handles the keys of the build screen; ok is false for keys it
// leaves to the browse keys.
func (m *Model) keyBuild(key string) (tea.Cmd, bool) {
	b := m.build
	switch key {
	case "esc":
		back := m.lastBrowse
		if back == "" {
			back = "collections"
		}
		m.switchView(back)
		return nil, true
	case "b":
		if b != nil && b.running {
			m.setError("a build is already running")
			return nil, true
		}
		return m.startBuild(), true
	case "s":
		if b != nil && b.running && m.cancel != nil {
			m.cancel()
			m.setStatus("stopping the build")
		}
		return nil, true
	}
	if b == nil {
		return nil, false
	}
	switch key {
	case "up", "k":
		b.cursor, b.follow = max(0, b.cursor-1), false
	case "down", "j":
		b.cursor, b.follow = min(len(b.steps)-1, b.cursor+1), false
	case "f":
		b.follow = true
		for i, st := range b.steps {
			if st.state == "running" {
				b.cursor = i
			}
		}
	case "l":
		st := b.steps[b.cursor]
		m.openPager("log › "+st.name, strings.Join(st.log, "\n"))
		m.pg.GotoBottom()
	default:
		return nil, false
	}
	return nil, true
}

// elapsed is how long a step ran, or has been running.
func (st step) elapsed() string {
	if st.start.IsZero() {
		return ""
	}
	end := st.end
	if end.IsZero() {
		end = time.Now()
	}
	d := end.Sub(st.start).Round(time.Second)
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
}
