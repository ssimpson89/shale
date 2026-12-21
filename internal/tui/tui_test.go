package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/ssimpson89/shale/internal/app"
	"github.com/ssimpson89/shale/internal/galaxy"
	"github.com/ssimpson89/shale/internal/lock"
	"github.com/ssimpson89/shale/internal/pypi"
	"github.com/ssimpson89/shale/internal/resolve"
	"github.com/ssimpson89/shale/internal/spec"
)

const testYML = `schema: shale/v1
image: ghcr.io/example/ee
platforms: [linux/amd64, linux/arm64]

python:
  packages:
    boto3:
    proxmoxer: ">=2.3"

system:
  runtime:
    - rsync

variants:
  default:
    base:
      image: rockylinux/rockylinux:10
    ansible_core: ">=2.20.0,<2.21"
    collections:
      ansible.posix: "2.2.2"
      community.general: "13.4.0"
  legacy:
    base:
      image: rockylinux/rockylinux:9-minimal
    ansible_core: ">=2.16.14,<2.17"
    collections:
      ansible.posix: "2.2.2"
      community.general: "11.4.9"
`

type fakeGalaxy map[string][]galaxy.VersionSummary

func (f fakeGalaxy) ListVersions(_ context.Context, ns, name string) ([]galaxy.VersionSummary, error) {
	vs, ok := f[ns+"."+name]
	if !ok {
		return nil, galaxy.ErrNotFound
	}
	return vs, nil
}
func (fakeGalaxy) GetVersion(context.Context, string, string, string) (*galaxy.VersionDetail, error) {
	return nil, galaxy.ErrNotFound
}
func (fakeGalaxy) Download(context.Context, string, string, string) error {
	return errors.New("no downloads in tests")
}

type fakePyPI struct{}

func (fakePyPI) Releases(context.Context, string) ([]pypi.Release, error) {
	var out []pypi.Release
	for _, v := range []string{"2.16.14", "2.17.0", "2.20.1"} {
		out = append(out, pypi.Release{Version: v})
	}
	return out, nil
}

func settings() app.Settings {
	g := fakeGalaxy{"community.vyos": {{Version: "5.0.0", RequiresAnsible: ">=2.16.0"}, {Version: "6.1.0", RequiresAnsible: ">=2.17.0"}}}
	return app.Settings{
		Galaxy: func(spec.GalaxyServer) resolve.GalaxySource { return g },
		PyPI:   fakePyPI{},
		Resolve: func(context.Context, *spec.File, *lock.Lock, resolve.Options) (*lock.Lock, error) {
			return &lock.Lock{Schema: lock.Schema, Variants: map[string]*lock.VariantLock{}}, nil
		},
	}
}

func newModel(t *testing.T, y string) (*Model, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "shale.yml"), []byte(y), 0o644); err != nil {
		t.Fatal(err)
	}
	m := New(Options{Dir: dir, Settings: settings(), NoHeld: true})
	m.ticking = true // no once-a-second redraw: commands come back alone
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	return m, dir
}

func keyMsg(k string) tea.KeyPressMsg {
	switch k {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "tab":
		return tea.KeyPressMsg{Code: tea.KeyTab}
	case "space":
		return tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	case "right":
		return tea.KeyPressMsg{Code: tea.KeyRight}
	}
	r := []rune(k)
	return tea.KeyPressMsg{Code: r[0], Text: k}
}

// press sends keys, running any command that comes back (one level, which
// is what the edit commands return) and feeding its message back in.
func press(m *Model, keys ...string) {
	for _, k := range keys {
		_, cmd := m.Update(keyMsg(k))
		if cmd != nil && (strings.Contains(k, "enter") || len(k) == 1) {
			switch msg := cmd().(type) {
			case previewMsg, buildMsg:
				m.Update(msg)
			}
		}
	}
}

func typeText(m *Model, s string) {
	for _, r := range s {
		m.Update(keyMsg(string(r)))
	}
}

func screen(m *Model) string { return ansi.Strip(m.View().Content) }

func disk(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "shale.yml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestBrowseFitsEightyColumns(t *testing.T) {
	m, _ := newModel(t, testYML)
	for _, v := range views {
		m.switchView(v)
		m.refresh()
		s := m.View().Content
		lines := strings.Split(s, "\n")
		if len(lines) != 24 {
			t.Errorf("%s: %d lines, want 24", v, len(lines))
		}
		for i, l := range lines {
			if w := lipgloss.Width(l); w > 80 {
				t.Errorf("%s line %d is %d wide: %q", v, i, w, ansi.Strip(l))
			}
		}
	}
	m.switchView("collections")
	m.refresh()
	s := screen(m)
	for _, want := range []string{"Pending   0 changes", "<a> add", "collections (2)", "community.general", "13.4.0", "11.4.9", "DEFAULT", "LEGACY"} {
		if !strings.Contains(s, want) {
			t.Errorf("screen lacks %q:\n%s", want, s)
		}
	}
}

func TestManyVariantsScrollColumns(t *testing.T) {
	y := testYML
	for i := range 6 {
		y += fmt.Sprintf("  extra%d:\n    base:\n      image: rockylinux/rockylinux:10\n    ansible_core: \">=2.20.0,<2.21\"\n", i)
	}
	m, _ := newModel(t, y)
	s := screen(m)
	if !strings.Contains(s, "‹ columns 1-") {
		t.Fatalf("no column marker:\n%s", s)
	}
	if strings.Contains(s, "EXTRA5") {
		t.Fatal("last variant shown before scrolling")
	}
	for range 10 {
		press(m, "right")
	}
	if s := screen(m); !strings.Contains(s, "EXTRA5") || strings.Contains(s, " DEFAULT ") {
		t.Errorf("scrolling right did not reach the last variant:\n%s", s)
	}
}

func TestSwitchView(t *testing.T) {
	m, _ := newModel(t, testYML)
	press(m, ":")
	typeText(m, "py")
	press(m, "enter")
	if m.view != "python" || !strings.Contains(screen(m), "boto3") {
		t.Fatalf("view %s:\n%s", m.view, screen(m))
	}
	press(m, ":")
	typeText(m, "zzz")
	press(m, "enter")
	if m.view != "python" || !strings.Contains(m.status, `no view "zzz"`) {
		t.Errorf("view %s status %q", m.view, m.status)
	}
	press(m, ":")
	typeText(m, "pro")
	press(m, "tab", "enter")
	if m.view != "problems" || !strings.Contains(screen(m), "shale.lock does not exist yet") {
		t.Errorf("problems:\n%s", screen(m))
	}
}

func TestFilter(t *testing.T) {
	m, _ := newModel(t, testYML)
	press(m, "/")
	typeText(m, "posix")
	if len(m.tbl.rows) != 1 || m.tbl.rows[0].key != "ansible.posix" {
		t.Fatalf("rows %v", m.tbl.rows)
	}
	press(m, "enter")
	if m.filter != "posix" || !strings.Contains(screen(m), "collections /posix") {
		t.Errorf("filter %q", m.filter)
	}
	press(m, "esc")
	if m.filter != "" || len(m.tbl.rows) != 2 {
		t.Errorf("esc kept filter %q", m.filter)
	}
}

func TestRemoveReviewWrite(t *testing.T) {
	m, dir := newModel(t, testYML)
	before := disk(t, dir)
	m.switchView("python")
	m.refresh()
	if m.selected() != "boto3" {
		t.Fatalf("selected %q", m.selected())
	}
	press(m, "x")
	if len(m.pending) != 1 || m.pending[0].Op != "remove" {
		t.Fatalf("pending %v status %q", m.pending, m.status)
	}
	if disk(t, dir) != before {
		t.Fatal("x wrote shale.yml")
	}
	if s := screen(m); !strings.Contains(s, "Pending   1 change") || !strings.Contains(s, "pending remove") {
		t.Errorf("screen:\n%s", s)
	}
	press(m, "r")
	if m.mode != review {
		t.Fatalf("mode %d", m.mode)
	}
	s := screen(m)
	for _, want := range []string{"review: 2 files will change", "-    boto3:", "remove boto3", "shale.lock"} {
		if !strings.Contains(s, want) {
			t.Errorf("review lacks %q:\n%s", want, s)
		}
	}
	press(m, "esc")
	if m.mode != browse || len(m.pending) != 1 {
		t.Fatal("esc did not keep editing")
	}
	press(m, "r", "enter")
	if strings.Contains(disk(t, dir), "boto3") || len(m.pending) != 0 {
		t.Errorf("not written:\n%s", disk(t, dir))
	}
	if !strings.Contains(m.status, "wrote shale.yml and shale.lock") {
		t.Errorf("status %q", m.status)
	}
}

func TestRemoveTwiceTakesItBack(t *testing.T) {
	m, _ := newModel(t, testYML)
	m.switchView("python")
	m.refresh()
	press(m, "x", "x")
	if len(m.pending) != 0 {
		t.Errorf("pending %v", m.pending)
	}
}

func TestAddToOneVariantThenDiscard(t *testing.T) {
	m, dir := newModel(t, testYML)
	before := disk(t, dir)
	press(m, "a")
	if m.mode != adding {
		t.Fatal("a did not open add")
	}
	typeText(m, "community.vyos")
	press(m, "space") // untick default
	press(m, "enter")
	if m.mode != browse || len(m.pending) != 1 || m.pending[0].Variant != "legacy" {
		t.Fatalf("mode %d pending %+v add err %q", m.mode, m.pending, m.add.err)
	}
	s := screen(m)
	if !strings.Contains(s, "community.vyos") || !strings.Contains(s, "collections (3)") {
		t.Errorf("no pending row:\n%s", s)
	}
	press(m, "r")
	if !strings.Contains(screen(m), `+      community.vyos: ">=5.0.0,<6"`) {
		t.Errorf("review:\n%s", screen(m))
	}
	press(m, "d")
	if len(m.pending) != 0 || disk(t, dir) != before {
		t.Error("discard kept changes or wrote")
	}
}

func TestAddErrorStaysOpen(t *testing.T) {
	m, _ := newModel(t, testYML)
	press(m, "a")
	typeText(m, "no.such")
	press(m, "enter")
	if m.mode != adding || !strings.Contains(m.add.err, "no.such not found") {
		t.Fatalf("mode %d err %q", m.mode, m.add.err)
	}
	if !strings.Contains(screen(m), "no.such not found") {
		t.Errorf("error not shown:\n%s", screen(m))
	}
	press(m, "esc")
	if m.mode != browse || len(m.pending) != 0 {
		t.Error("esc did not cancel")
	}
	press(m, "a")
	typeText(m, "notacollection")
	press(m, "enter")
	if m.add.err == "" {
		t.Error("bad name accepted")
	}
}

func TestQuitAsksWhenPending(t *testing.T) {
	m, _ := newModel(t, testYML)
	if _, cmd := m.Update(keyMsg("q")); cmd == nil {
		t.Fatal("q with nothing pending did not quit")
	}
	m.switchView("python")
	m.refresh()
	press(m, "x")
	if _, cmd := m.Update(keyMsg("q")); cmd != nil {
		t.Fatal("q with pending quit at once")
	}
	if !strings.Contains(m.status, "press q again") {
		t.Errorf("status %q", m.status)
	}
	if _, cmd := m.Update(keyMsg("q")); cmd == nil {
		t.Fatal("second q did not quit")
	}
}

func TestBuildView(t *testing.T) {
	m, _ := newModel(t, testYML)
	m.o.Build = func(ctx context.Context, ws *app.Workspace, s app.Settings, o app.BuildOptions, done func(*app.BuildOutput)) error {
		for _, v := range ws.File.VariantNames() {
			fmt.Fprintf(s.Progress, "building %s\nSTEP 1/2: FROM base\rprogress\n", v)
			done(&app.BuildOutput{Variant: v, Tag: "ee:" + v, ImageID: "abc", Checks: []app.CheckResult{{Name: "ansible", OK: true}}})
		}
		return nil
	}
	press(m, "b")
	if m.view != "builds" || m.build == nil {
		t.Fatalf("view %s status %q", m.view, m.status)
	}
	for msg := range m.build.events {
		m.Update(msg)
		if msg.kind == "finish" {
			break
		}
	}
	b := m.build
	if b.running || b.err != nil || len(b.steps) != 3 {
		t.Fatalf("running %v err %v steps %+v", b.running, b.err, b.steps)
	}
	for _, st := range b.steps {
		if st.state != "ok" {
			t.Errorf("step %s is %s", st.name, st.state)
		}
	}
	if got := b.steps[2].log; strings.Join(got, "|") != "building legacy|STEP 1/2: FROM base|progress|built ee:legacy (abc)|ok    ansible" {
		t.Errorf("legacy log %q", got)
	}
	s := screen(m)
	for _, want := range []string{"✓ update shale.lock", "✓ build default", "✓ build legacy", "log › build legacy", "ok    ansible"} {
		if !strings.Contains(s, want) {
			t.Errorf("build screen lacks %q:\n%s", want, s)
		}
	}
	press(m, "l")
	if m.mode != pager || !strings.Contains(screen(m), "built ee:legacy") {
		t.Errorf("full log:\n%s", screen(m))
	}
	press(m, "esc", "esc")
	if m.view != "collections" {
		t.Errorf("esc went to %s", m.view)
	}
}

func TestBuildFailureMarksStep(t *testing.T) {
	m, _ := newModel(t, testYML)
	m.o.Build = func(ctx context.Context, ws *app.Workspace, s app.Settings, o app.BuildOptions, done func(*app.BuildOutput)) error {
		fmt.Fprintln(s.Progress, "building default")
		return errors.New("engine said no")
	}
	press(m, "b")
	for msg := range m.build.events {
		m.Update(msg)
		if msg.kind == "finish" {
			break
		}
	}
	st := m.build.steps[1]
	if st.state != "failed" || !strings.Contains(strings.Join(st.log, "\n"), "engine said no") {
		t.Errorf("step %+v", st)
	}
	if m.build.steps[2].state != "not run" {
		t.Errorf("later step %s", m.build.steps[2].state)
	}
	if !strings.Contains(screen(m), "✗ build default") || !strings.Contains(screen(m), "failed") {
		t.Errorf("screen:\n%s", screen(m))
	}
}

func TestUnreadableProjectOpensOnProblems(t *testing.T) {
	m, _ := newModel(t, "schema: shale/v1\nbogus: true\n")
	if m.view != "problems" {
		t.Fatalf("view %s", m.view)
	}
	if !strings.Contains(screen(m), "bogus") {
		t.Errorf("screen:\n%s", screen(m))
	}
	m.switchView("collections")
	press(m, "a")
	if m.mode == adding || !strings.Contains(m.status, "fix the problems first") {
		t.Errorf("mode %d status %q", m.mode, m.status)
	}
}

func TestHelp(t *testing.T) {
	m, _ := newModel(t, testYML)
	press(m, "?")
	if m.mode != pager || !strings.Contains(screen(m), "switch view; type the start of a name") {
		t.Fatalf("help:\n%s", screen(m))
	}
	press(m, "esc")
	if m.mode != browse {
		t.Error("esc did not close help")
	}
}

func TestDetails(t *testing.T) {
	m, _ := newModel(t, testYML)
	m.held = map[string][]string{"community.general": {"legacy: 12.0.0 available; shale.yml pins 11.4.9"}}
	press(m, "down", "enter")
	s := screen(m)
	for _, want := range []string{"details › community.general", "shale.yml", "12.0.0 available"} {
		if !strings.Contains(s, want) {
			t.Errorf("details lack %q:\n%s", want, s)
		}
	}
}

func TestParseHeld(t *testing.T) {
	m, _ := newModel(t, testYML)
	got := parseHeld(m.ws, []string{"legacy: community.general 12.0.0 available; shale.yml pins 11.4.9", "default: ansible-core 2.21.0 available; shale.yml allows >=2.20.0,<2.21"})
	if got["community.general"][0] != "legacy: 12.0.0 available; shale.yml pins 11.4.9" || len(got["ansible-core"]) != 1 {
		t.Errorf("%v", got)
	}
}

func TestEscWhileAddResolvesDropsIt(t *testing.T) {
	m, _ := newModel(t, testYML)
	press(m, "a")
	typeText(m, "community.vyos")
	_, cmd := m.Update(keyMsg("enter"))
	if m.busy == "" || cmd == nil {
		t.Fatal("enter did not start resolving")
	}
	press(m, "esc")
	m.Update(cmd()) // the result comes after esc
	if len(m.pending) != 0 || m.busy != "" || m.mode != browse || m.status != "add cancelled" {
		t.Errorf("pending %v busy %q mode %d status %q", m.pending, m.busy, m.mode, m.status)
	}
}

func TestHeldSurvivesWrite(t *testing.T) {
	m, _ := newModel(t, testYML)
	m.looking = true // a lookup started before the write
	m.switchView("python")
	m.refresh()
	press(m, "x", "r", "enter")
	m.Update(heldMsg{lines: []string{"default: proxmoxer 3.0.0 available; shale.yml allows >=2.3"}})
	if m.looking || len(m.held["proxmoxer"]) != 1 {
		t.Fatalf("looking %v held %v", m.looking, m.held)
	}
	if s := screen(m); !strings.Contains(s, "newer: default 3.0.0") {
		t.Errorf("note missing:\n%s", s)
	}
}

func TestDependenciesAreFaint(t *testing.T) {
	m, _ := newModel(t, testYML)
	vl := &lock.VariantLock{Python: map[string]*lock.PythonLock{"linux/amd64": {Wheels: []lock.PythonPin{{Name: "boto3", Version: "1.0"}, {Name: "botocore", Version: "1.0"}}}}}
	m.ws.Lock = &lock.Lock{Schema: lock.Schema, Variants: map[string]*lock.VariantLock{"default": vl, "legacy": vl}}
	m.switchView("python")
	m.refresh()
	dep := map[string]bool{}
	for _, r := range m.tbl.rows {
		dep[r.key] = r.dep
	}
	if dep["boto3"] || dep["proxmoxer"] || !dep["botocore"] {
		t.Errorf("dep %v", dep)
	}
}

func TestReviewLockWithoutMoves(t *testing.T) {
	m, _ := newModel(t, testYML)
	m.pending = []app.Edit{{Op: "update", Entry: app.Entry{Name: "boto3"}}}
	m.preview = &app.Preview{Change: app.Change{Lock: &app.LockResult{Changed: true}}}
	press(m, "r")
	if s := screen(m); !strings.Contains(s, "1 file will change") || !strings.Contains(s, "no versions move") {
		t.Errorf("review:\n%s", s)
	}
}

func TestNoWriteWhileBuilding(t *testing.T) {
	m, dir := newModel(t, testYML)
	before := disk(t, dir)
	m.switchView("python")
	m.refresh()
	press(m, "x")
	m.build = &buildState{running: true}
	press(m, "r", "enter")
	if disk(t, dir) != before || !strings.Contains(m.status, "a build is running") {
		t.Errorf("status %q", m.status)
	}
}

func TestLongNameFitsWhenThereIsRoom(t *testing.T) {
	y := strings.Replace(testYML, `ansible.posix: "2.2.2"`+"\n      community", `ansible.posix: "2.2.2"`+"\n      community.library_inventory_filtering_v1: \"1.1.5\"\n      community", 1)
	m, _ := newModel(t, y)
	if s := screen(m); !strings.Contains(s, "community.library_inventory_filtering_v1 ") {
		t.Errorf("name cut:\n%s", s)
	}
}

func TestBuildTestsFailedSaysSo(t *testing.T) {
	m, _ := newModel(t, testYML)
	m.o.Build = func(ctx context.Context, ws *app.Workspace, s app.Settings, o app.BuildOptions, done func(*app.BuildOutput)) error {
		for _, v := range ws.File.VariantNames() {
			done(&app.BuildOutput{Variant: v, Tag: "ee:" + v, Checks: []app.CheckResult{{Name: "collections", OK: v != "default", Detail: "missing"}}})
		}
		return nil
	}
	press(m, "b")
	for msg := range m.build.events {
		m.Update(msg)
		if msg.kind == "finish" {
			break
		}
	}
	if !m.failed || !strings.Contains(m.status, "image tests failed for default") {
		t.Errorf("status %q", m.status)
	}
	if s := screen(m); !strings.Contains(s, "log › build default") || len(strings.Split(m.View().Content, "\n")) != 24 {
		t.Errorf("screen:\n%s", s)
	}
}

// manyVariants is testYML with n more variants, extra0 to extra<n-1>.
func manyVariants(n int) string {
	y := testYML
	for i := range n {
		y += fmt.Sprintf("  extra%d:\n    base:\n      image: rockylinux/rockylinux:10\n    ansible_core: \">=2.20.0,<2.21\"\n", i)
	}
	return y
}

func selectRow(t *testing.T, m *Model, key string) {
	t.Helper()
	m.refresh()
	for i, r := range m.tbl.rows {
		if r.key == key {
			m.cursor = i
			return
		}
	}
	t.Fatalf("no row %q in %s", key, m.view)
}

func drain(m *Model) tea.Cmd {
	for msg := range m.build.events {
		cmd := m.onBuild(msg)
		m.refresh()
		if msg.kind == "finish" {
			return cmd
		}
	}
	return nil
}

func TestBuildEventsEndWhenFinishIsTaken(t *testing.T) {
	m, _ := newModel(t, testYML)
	m.o.Build = func(context.Context, *app.Workspace, app.Settings, app.BuildOptions, func(*app.BuildOutput)) error {
		return nil
	}
	press(m, "b")
	done := make(chan struct{})
	go func() {
		for range m.build.events { // takes the finish, as a stray listen can
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("events never closed after finish")
	}
	if msg := m.listen()(); msg != nil {
		t.Errorf("listen after the end gave %v", msg)
	}
}

func TestPendingStaysWritableAfterBuildWritesLock(t *testing.T) {
	m, dir := newModel(t, testYML)
	m.o.Build = func(context.Context, *app.Workspace, app.Settings, app.BuildOptions, func(*app.BuildOutput)) error {
		return nil
	}
	press(m, "b")
	m.switchView("python")
	selectRow(t, m, "boto3")
	press(m, "x")
	cmd := drain(m)
	if _, err := os.Stat(filepath.Join(dir, "shale.lock")); err != nil {
		t.Fatalf("build did not write shale.lock: %v", err)
	}
	if cmd == nil {
		t.Fatal("pending changes not worked out again")
	}
	m.Update(cmd())
	if len(m.pending) != 1 {
		t.Fatalf("pending %v status %q", m.pending, m.status)
	}
	m.switchView("python")
	press(m, "r", "enter")
	if strings.Contains(disk(t, dir), "boto3") || m.failed {
		t.Errorf("status %q, shale.yml:\n%s", m.status, disk(t, dir))
	}
}

func TestPendingMatchesKindAndName(t *testing.T) {
	y := strings.Replace(testYML, "    - rsync\n", "    - rsync\n    - docker\n", 1)
	y = strings.Replace(y, "    boto3:\n", "    boto3:\n    docker:\n", 1)
	m, _ := newModel(t, y)
	m.switchView("python")
	selectRow(t, m, "docker")
	press(m, "x")
	m.switchView("system")
	selectRow(t, m, "docker")
	if note := m.tbl.rows[m.cursor].cells[len(m.tbl.cols)-1]; note != "" {
		t.Errorf("system docker shows the python change: %q", note)
	}
	press(m, "x")
	if len(m.pending) != 2 || m.pending[1].Entry.Kind != "system" {
		t.Errorf("pending %+v status %q", m.pending, m.status)
	}
	press(m, "x")
	if len(m.pending) != 1 || m.pending[0].Entry.Kind != "python" {
		t.Errorf("taking back the system remove: pending %+v", m.pending)
	}
}

func TestDirectIsPerKind(t *testing.T) {
	y := strings.Replace(testYML, "    - rsync\n", "    - rsync\n    - docker\n", 1)
	m, _ := newModel(t, y)
	vl := &lock.VariantLock{Python: map[string]*lock.PythonLock{"linux/amd64": {Wheels: []lock.PythonPin{{Name: "boto3", Version: "1.0"}, {Name: "docker", Version: "7.0"}}}}}
	m.ws.Lock = &lock.Lock{Schema: lock.Schema, Variants: map[string]*lock.VariantLock{"default": vl, "legacy": vl}}
	m.switchView("python")
	selectRow(t, m, "docker")
	if !m.tbl.rows[m.cursor].dep {
		t.Error("python docker is marked direct because of the system package")
	}
}

func TestEnterOpensProblem(t *testing.T) {
	m, _ := newModel(t, testYML)
	m.switchView("problems")
	m.refresh()
	press(m, "enter")
	if m.mode != pager || !strings.Contains(screen(m), m.tbl.rows[0].cells[0]) {
		t.Errorf("mode %d screen:\n%s", m.mode, screen(m))
	}
}

func TestDevNullIsNotATerminal(t *testing.T) {
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if IsTerminal(f) {
		t.Error("/dev/null counted as a terminal")
	}
}

func TestAddVariantsScroll(t *testing.T) {
	m, _ := newModel(t, manyVariants(30))
	press(m, "a")
	for range 25 {
		press(m, "tab")
	}
	s := screen(m)
	if !strings.Contains(s, "extra23") || !strings.Contains(s, "of 32") || len(strings.Split(s, "\n")) != 24 {
		t.Errorf("selected variant not shown:\n%s", s)
	}
}

func TestBuildStepsScroll(t *testing.T) {
	m, _ := newModel(t, manyVariants(30))
	b := &buildState{title: "many"}
	for _, v := range m.ws.File.VariantNames() {
		b.steps = append(b.steps, step{name: "build " + v, state: "ok", log: []string{"log of " + v}})
	}
	b.cursor = 27
	m.build = b
	m.switchView("builds")
	s := screen(m)
	if !strings.Contains(s, "build extra25 ") || !strings.Contains(s, "log of extra25") || len(strings.Split(s, "\n")) != 24 {
		t.Errorf("selected step or its log not shown:\n%s", s)
	}
}

func TestBrowseShortcutsAndEmptyTable(t *testing.T) {
	m, _ := newModel(t, app.Starter(app.NativePlatform()))
	m.Update(tea.WindowSizeMsg{Width: 42, Height: 14})
	if !strings.Contains(screen(m), "Press a to add a collection") {
		t.Fatal(screen(m))
	}
	for _, l := range strings.Split(m.View().Content, "\n") {
		if lipgloss.Width(l) > 42 {
			t.Fatalf("line too wide: %q", l)
		}
	}
	press(m, "tab")
	if m.view != "python" {
		t.Fatal(m.view)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	if m.view != "collections" {
		t.Fatal(m.view)
	}
}

func TestPendingEditsRequireReview(t *testing.T) {
	m, dir := newModel(t, testYML)
	before := disk(t, dir)
	press(m, "tab", "x")
	m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	if len(m.pending) != 1 || !strings.Contains(m.status, "discard") {
		t.Fatalf("reload: %s", screen(m))
	}
	press(m, "b")
	if m.mode != review || m.build != nil || disk(t, dir) != before {
		t.Fatalf("build: %s", screen(m))
	}
	press(m, "esc")
	if len(m.pending) != 1 {
		t.Fatal("lost pending edit")
	}
}

func TestBuildInCILeavesMissingLockAlone(t *testing.T) {
	m, dir := newModel(t, testYML)
	m.s.CI = true
	press(m, "b")
	drain(m)
	if !strings.Contains(m.status, "--locked") || m.build.steps[1].state != "not run" {
		t.Fatalf("%s", screen(m))
	}
	if _, err := os.Stat(filepath.Join(dir, "shale.lock")); !os.IsNotExist(err) {
		t.Fatal("created lock in CI")
	}
}

func TestRangeEditsOnlySelectedDeclaration(t *testing.T) {
	m, dir := newModel(t, testYML)
	before := disk(t, dir)
	m.s.Galaxy = func(spec.GalaxyServer) resolve.GalaxySource {
		return fakeGalaxy{"community.general": {{Version: "11.4.9"}, {Version: "13.4.0"}}}
	}
	press(m, "down", "e")
	if m.input.Value() != "13.4.0" {
		t.Fatal(screen(m))
	}
	press(m, "tab")
	if m.input.Value() != "11.4.9" || !strings.Contains(screen(m), "variant legacy") {
		t.Fatal(screen(m))
	}
	m.input.SetValue(">=11,<12")
	press(m, "enter")
	if len(m.pending) != 1 || m.pending[0].Variant != "legacy" || disk(t, dir) != before {
		t.Fatal(screen(m))
	}
	press(m, "r", "enter")
	if got := disk(t, dir); !strings.Contains(got, ">=11,<12") || !strings.Contains(got, "13.4.0") {
		t.Fatal(got)
	}
}

func TestRangeEditsPendingPython(t *testing.T) {
	m, _ := newModel(t, testYML)
	press(m, "tab", "down", "e")
	if m.input.Value() != ">=2.3" {
		t.Fatal(screen(m))
	}
	m.input.SetValue(">=2.4")
	press(m, "enter", "e")
	if m.input.Value() != ">=2.4" {
		t.Fatal(screen(m))
	}
}

func TestSearchChoosesNameWithoutAdding(t *testing.T) {
	m, dir := newModel(t, testYML)
	before := disk(t, dir)
	press(m, "s")
	typeText(m, "vyos")
	if !strings.Contains(screen(m), "galaxy.ansible.com") {
		t.Fatal(screen(m))
	}
	m.Update(searchMsg{state: m.search, names: []string{"other.roles", "community.vyos"}})
	press(m, "down", "enter")
	if m.mode != adding || m.input.Value() != "community.vyos" || len(m.pending) != 0 {
		t.Fatal(screen(m))
	}
	press(m, "enter")
	if len(m.pending) != 1 || disk(t, dir) != before {
		t.Fatal(screen(m))
	}
}

func TestCancelledSearchIgnoresLateResults(t *testing.T) {
	m, _ := newModel(t, testYML)
	press(m, "s")
	old := m.search
	typeText(m, "test")
	_, cmd := m.Update(keyMsg("enter"))
	if cmd == nil || old.cancel == nil {
		t.Fatal("search did not start")
	}
	press(m, "esc", "s")
	m.Update(searchMsg{state: old, names: []string{"unwanted.result"}})
	if len(m.search.names) != 0 {
		t.Fatal(screen(m))
	}
}

func TestRangeClearPreservesCollectionSource(t *testing.T) {
	m, dir := newModel(t, strings.Replace(testYML, `ansible.posix: "2.2.2"`, `ansible.posix: {version: "2.2.2", source: galaxy}`, 1))
	press(m, "e")
	m.input.SetValue("")
	press(m, "enter")
	if len(m.pending) != 1 {
		t.Fatal(screen(m))
	}
	press(m, "r", "enter")
	if m.failed {
		t.Fatal(screen(m))
	}
	ws, err := app.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if c := ws.File.Variants["default"].Collections["ansible.posix"]; c.Version != "" || c.Source != "galaxy" {
		t.Fatal(disk(t, dir))
	}
}
