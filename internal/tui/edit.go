package tui

import (
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/ssimpson89/shale/internal/app"
	"github.com/ssimpson89/shale/internal/pypi"
	"github.com/ssimpson89/shale/internal/spec"
)

// addState is the add screen: what kind is being added, which variants get
// it, and the last error.
type addState struct {
	kind     string
	variants []string
	on       []bool
	col      int
	err      string
	ranges   []app.Edit // one per declaration when editing an existing range
}

// startRange edits the actual YAML requirement, not a resolved pin. A
// collection can be declared separately in several variants.
func (m *Model) startRange() tea.Cmd {
	if !m.usable() {
		return nil
	}
	kind, name := kinds[m.view], m.selected()
	if name == "" || (kind != "python" && kind != "collection") {
		m.setError("select a collection or Python package to edit")
		return nil
	}
	f := m.ws.File
	if m.preview != nil {
		f = m.preview.File()
	}
	a := addState{kind: kind}
	collect := func(variant string, d spec.Definition) {
		entry := app.Entry{Kind: kind, Name: name}
		if kind == "collection" {
			c, ok := d.Collections[name]
			if !ok {
				return
			}
			entry.Range = c.Version
		} else {
			if d.Python == nil {
				return
			}
			entry.Name = ""
			for pkg, rng := range d.Python.Packages {
				if pypi.NormalizeName(pkg) == pypi.NormalizeName(name) {
					entry.Name, entry.Range = pkg, rng
					break
				}
			}
			if entry.Name == "" {
				return
			}
		}
		a.ranges = append(a.ranges, app.Edit{Op: "range", Entry: entry, Variant: variant})
	}
	collect("", f.Shared)
	for _, v := range f.VariantOrder {
		collect(v, f.Variants[v].Definition)
	}
	if len(a.ranges) == 0 {
		m.setError("no editable range in shale.yml. Press enter for details")
		return nil
	}
	m.add = a
	m.startInput(adding, a.ranges[0].Entry.Range)
	return nil
}

// startAdd opens the add screen for the current view's kind, with the input
// set to prefill.
func (m *Model) startAdd(prefill string) tea.Cmd {
	kind := kinds[m.view]
	if kind == "" {
		m.setError("a adds on the collections, python and system views")
		return nil
	}
	if !m.usable() {
		return nil
	}
	vs := m.ws.File.VariantNames()
	on := make([]bool, len(vs))
	for i := range on {
		on[i] = true
	}
	m.add = addState{kind: kind, variants: vs, on: on}
	m.startInput(adding, prefill)
	return nil
}

func (m *Model) keyAdd(k tea.KeyPressMsg) tea.Cmd {
	a := &m.add
	if m.busy != "" && k.String() != "esc" {
		return nil
	}
	if len(a.ranges) > 0 && (k.String() == "tab" || k.String() == "shift+tab") {
		a.ranges[a.col].Entry.Range = m.input.Value()
		step := 1
		if k.String() == "shift+tab" {
			step = -1
		}
		a.col = (a.col + step + len(a.ranges)) % len(a.ranges)
		a.err = ""
		m.startInput(adding, a.ranges[a.col].Entry.Range)
		return nil
	}
	switch k.String() {
	case "esc":
		m.mode = browse
		if m.stopBusy != nil {
			m.stopBusy() // the result is dropped when it comes
		}
		return nil
	case "tab":
		a.col = (a.col + 1) % len(a.on)
		return nil
	case "shift+tab":
		a.col = (a.col + len(a.on) - 1) % len(a.on)
		return nil
	case "space":
		if len(a.ranges) > 0 {
			return nil
		}
		a.on[a.col] = !a.on[a.col]
		a.err = ""
		return nil
	case "enter":
		edits, err := m.addEdits()
		if err != nil {
			a.err = err.Error()
			return nil
		}
		a.err = ""
		return m.propose(append(slices.Clone(m.pending), edits...), true)
	}
	a.err = ""
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(k)
	return cmd
}

// addEdits turns the add screen into edits: one at the shared top level when
// every variant is picked, else one per picked variant.
func (m *Model) addEdits() ([]app.Edit, error) {
	a := m.add
	if len(a.ranges) > 0 {
		edit := a.ranges[a.col]
		edit.Entry.Range = strings.TrimSpace(m.input.Value())
		return []app.Edit{edit}, nil
	}
	name, rng, hasRange := strings.Cut(strings.TrimSpace(m.input.Value()), "@")
	if err := checkName(a.kind, name); err != nil {
		return nil, err
	}
	if hasRange && rng == "" {
		return nil, fmt.Errorf("give a range after @, for example %s@>=1,<2", name)
	}
	if hasRange && a.kind == "system" {
		return nil, fmt.Errorf("system packages take no version")
	}
	e := app.Entry{Kind: a.kind, Name: name, Range: rng}
	var picked []string
	for i, on := range a.on {
		if on {
			picked = append(picked, a.variants[i])
		}
	}
	switch {
	case len(picked) == 0:
		return nil, fmt.Errorf("pick at least one variant (space)")
	case len(picked) == len(a.variants):
		return []app.Edit{{Op: "add", Entry: e}}, nil
	}
	var out []app.Edit
	for _, v := range picked {
		out = append(out, app.Edit{Op: "add", Entry: e, Variant: v})
	}
	return out, nil
}

func (m *Model) keyReview(k tea.KeyPressMsg) tea.Cmd {
	switch k.String() {
	case "esc", "q":
		m.mode = browse
	case "d":
		m.pending, m.preview, m.mode = nil, nil, browse
		m.setStatus("pending changes discarded")
	case "enter":
		m.mode = browse
		m.write()
	default:
		var cmd tea.Cmd
		m.pg, cmd = m.pg.Update(k)
		return cmd
	}
	return nil
}

// write writes the previewed shale.yml and shale.lock.
func (m *Model) write() {
	if m.preview == nil || !m.usable() {
		return
	}
	if m.build != nil && m.build.running {
		m.setError("a build is running; write when it finishes, or s on :builds stops it")
		return
	}
	unlock, err := m.ws.Exclusive()
	if err != nil {
		m.showError(err)
		return
	}
	err = m.preview.Write()
	unlock()
	if err != nil {
		m.showError(err)
		return
	}
	var wrote []string
	if m.preview.Diff != "" {
		wrote = append(wrote, "shale.yml")
	}
	if m.preview.Lock != nil && m.preview.Lock.Changed {
		wrote = append(wrote, "shale.lock")
	}
	m.reload()
	if len(wrote) == 0 {
		m.setStatus("nothing changed")
		return
	}
	m.setStatus("wrote " + strings.Join(wrote, " and "))
}

// files says which files the preview changes.
func (m *Model) files() int {
	n := 0
	if m.preview != nil && m.preview.Diff != "" {
		n++
	}
	if m.preview != nil && m.preview.Lock != nil && m.preview.Lock.Changed {
		n++
	}
	return n
}

// openReview fills the pager with the pending changes, the shale.yml diff and
// what moves in shale.lock.
func (m *Model) openReview() {
	var b strings.Builder
	heading := func(title string) { b.WriteString(" " + hdrStyle.Render(title) + "\n") }
	heading("Pending changes")
	for _, e := range m.pending {
		b.WriteString("   " + describe(e) + "\n")
	}
	b.WriteString("\n")
	heading("shale.yml")
	if m.preview.Diff == "" {
		b.WriteString("   no change\n")
	}
	for _, l := range diffBody(m.preview.Diff) {
		switch {
		case strings.HasPrefix(l, "+"):
			l = addStyle.Render(l)
		case strings.HasPrefix(l, "-"):
			l = delStyle.Render(l)
		case strings.HasPrefix(l, "@@"):
			l = dimStyle.Render(l)
		}
		b.WriteString(" " + l + "\n")
	}
	b.WriteString("\n")
	heading("shale.lock")
	switch {
	case m.preview.Lock == nil || !m.preview.Lock.Changed:
		b.WriteString("   no change\n")
	case len(m.preview.Lock.Summary) == 0:
		b.WriteString("   no versions move; only recorded details change\n")
	}
	if m.preview.Lock != nil {
		for _, l := range m.preview.Lock.Summary {
			b.WriteString("   " + l + "\n")
		}
	}
	m.pgName = "review"
	m.sizePager()
	m.pg.SetContent(b.String())
	m.pg.GotoTop()
}

// diffBody drops the --- and +++ lines of a unified diff.
func diffBody(d string) []string {
	var out []string
	for _, l := range strings.Split(strings.TrimRight(d, "\n"), "\n") {
		if l == "" || strings.HasPrefix(l, "--- ") || strings.HasPrefix(l, "+++ ") {
			continue
		}
		out = append(out, l)
	}
	return out
}

// describe is one pending change in words.
func describe(e app.Edit) string {
	where := "the shared section"
	if e.Variant != "" {
		where = "variant " + e.Variant
	}
	switch e.Op {
	case "range":
		if e.Entry.Range == "" {
			return "clear the range for " + e.Entry.Name + " in " + where
		}
		return "set " + e.Entry.Name + " to " + e.Entry.Range + " in " + where
	case "add":
		s := "add " + e.Entry.Kind + " " + e.Entry.Name
		if e.Entry.Range != "" {
			s += " " + e.Entry.Range
		}
		return s + " to " + where
	case "remove":
		return "remove " + e.Entry.Name
	case "update":
		if e.Entry.Name == "*" {
			return "update everything"
		}
		return "update " + e.Entry.Name
	}
	return e.Op + " " + e.Entry.Name
}
