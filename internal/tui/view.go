package tui

import (
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/ssimpson89/shale/internal/app"
	"github.com/ssimpson89/shale/internal/lock"
)

var (
	accent   = lipgloss.Color("#16b364") // Quantic green
	ink      = lipgloss.Color("#13161b")
	accentFg = lipgloss.NewStyle().Foreground(accent)
	keyStyle = lipgloss.NewStyle().Foreground(accent).Bold(true)
	selStyle = lipgloss.NewStyle().Background(accent).Foreground(ink)
	dimStyle = lipgloss.NewStyle().Faint(true)
	errStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#f04438"))
	addStyle = lipgloss.NewStyle().Foreground(accent)
	delStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#f04438"))
	hdrStyle = lipgloss.NewStyle().Bold(true)
)

const helpText = `Everywhere
  :            switch view; type the start of a name, tab completes it
               collections, python, system, variants, problems, builds
  /            filter the rows; esc clears the filter
  ?            this list
  q            quit (asks again when changes are pending or a build runs)
  ctrl+c       quit at once
  ctrl+r       read shale.yml and shale.lock again (drops pending changes)

Tables
  up/down j/k  move           pgup/pgdown  page          g/G  first/last
  left/right   scroll the variant columns when they do not all fit
  enter        details: what asked for it, in which variant, newer releases

Changing (collections, python, system)
  a            add: type name or name@range; tab picks a variant, space ticks it
  x            remove the selected entry (again takes it back)
  u            update the selected entry to the newest version shale.yml allows
  U            update everything, rpm errata included
  r            review: the shale.yml diff and what moves in shale.lock
               enter writes both, esc keeps editing, d discards

Nothing is written until you accept the review.

Building
  b            build every variant for this machine and test the images
  :builds      the build: steps with state and time, the selected step's log
  l            the selected step's full log      f  follow the running step
  s            stop the build                    esc  back; the build continues`

// table is what the browse screen shows. The first column stays put, the
// middle ones scroll sideways, and the last one is cut first when flex.
type table struct {
	title string
	cols  []string
	rows  [][]string
	keys  []string // the name each row acts on
	dim   []bool   // a pending row
	flex  bool
}

// refresh rebuilds the table for the current view and keeps the cursor in it.
func (m *Model) refresh() {
	m.tbl = m.buildTable()
	if f := strings.ToLower(m.filter); f != "" {
		t := m.tbl
		var rows [][]string
		var keys []string
		var dim []bool
		for i, r := range t.rows {
			if strings.Contains(strings.ToLower(strings.Join(r, " ")), f) {
				rows, keys, dim = append(rows, r), append(keys, t.keys[i]), append(dim, t.dim[i])
			}
		}
		m.tbl.rows, m.tbl.keys, m.tbl.dim = rows, keys, dim
	}
	n, body := len(m.tbl.rows), m.bodyHeight()
	m.cursor = max(0, min(m.cursor, n-1))
	if m.cursor < m.offset {
		m.offset = m.cursor
	}
	if m.cursor >= m.offset+body {
		m.offset = m.cursor - body + 1
	}
	m.offset = max(0, min(m.offset, n-body))
}

func (m *Model) buildTable() table {
	t := table{title: m.view}
	add := func(key string, dim bool, cells ...string) {
		t.rows, t.keys, t.dim = append(t.rows, cells), append(t.keys, key), append(t.dim, dim)
	}
	switch m.view {
	case "collections", "python", "system":
		if m.ws == nil {
			t.cols = []string{"NAME"}
			t.title += " (shale.yml cannot be read, see :problems)"
			return t
		}
		o, err := app.Show(m.ws, "")
		if err != nil {
			t.cols = []string{"NAME"}
			t.title += " (" + err.Error() + ")"
			return t
		}
		variants := o.Packages.Columns[2:]
		t.cols = append(append([]string{"NAME"}, variants...), "NOTE")
		t.flex = true
		seen := map[string]bool{}
		for _, r := range o.Packages.Rows {
			if r[0] != m.view {
				continue
			}
			seen[r[1]] = true
			add(r[1], false, append(slices.Clone(r[1:]), m.note(r[1]))...)
		}
		// Pending adds of something not there yet get a row of their own.
		for _, e := range m.pending {
			if e.Op != "add" || kinds[m.view] != e.Entry.Kind || seen[e.Entry.Name] {
				continue
			}
			seen[e.Entry.Name] = true
			cells := []string{e.Entry.Name}
			for _, v := range variants {
				c := "-"
				if m.addsTo(e.Entry.Name, strings.ToLower(v)) {
					c = "new"
				}
				cells = append(cells, c)
			}
			add(e.Entry.Name, true, append(cells, m.note(e.Entry.Name))...)
		}
	case "variants":
		t.cols, t.flex = []string{"VARIANT", "ANSIBLE CORE", "PLATFORMS", "BASE"}, true
		if m.ws == nil {
			return t
		}
		if o, err := app.Show(m.ws, ""); err == nil {
			for _, r := range o.Variants.Rows {
				add(r[0], false, r[0], r[2], r[3], r[1])
			}
		}
	case "problems":
		t.cols, t.flex = []string{"CHECK", "WHERE", "PROBLEM"}, true
		if m.err != nil {
			for _, l := range strings.Split(strings.TrimSpace(m.err.Error()), "\n") {
				add("", false, "shale.yml", "", strings.TrimSpace(l))
			}
		}
		if m.ws != nil {
			for _, st := range app.CheckSteps(m.ws) {
				if len(st.Findings) == 0 {
					add("", false, st.Name, "", "ok")
				}
				for _, f := range st.Findings {
					add("", false, st.Name, f.Path, f.Message)
				}
			}
		}
		bad := 0
		for _, r := range t.rows {
			if r[2] != "ok" {
				bad++
			}
		}
		t.title = fmt.Sprintf("problems (%d)", bad)
		return t
	}
	t.title = fmt.Sprintf("%s (%d)", m.view, len(t.rows))
	return t
}

// addsTo says whether a pending add puts name in variant.
func (m *Model) addsTo(name, variant string) bool {
	return slices.ContainsFunc(m.pending, func(e app.Edit) bool {
		return e.Op == "add" && e.Entry.Name == name && (e.Variant == "" || e.Variant == variant)
	})
}

// note is the NOTE column: pending changes first, then newer releases that
// shale.yml keeps out.
func (m *Model) note(name string) string {
	var parts []string
	for _, e := range m.pending {
		if e.Entry.Name != name {
			continue
		}
		switch e.Op {
		case "add":
			parts = append(parts, "+ "+strings.TrimPrefix(describe(e), "add "+e.Entry.Kind+" "+name+" "))
		case "remove":
			parts = append(parts, "- remove")
		case "update":
			parts = append(parts, "~ update")
		}
	}
	if len(parts) > 0 {
		parts[0] = "pending " + parts[0]
	}
	parts = append(parts, m.held[name]...)
	return strings.Join(parts, "; ")
}

// bodyHeight is how many rows the browse table shows.
func (m *Model) bodyHeight() int { return max(1, m.h-8) }

// View draws the screen.
func (m *Model) View() tea.View {
	var s string
	switch {
	case m.mode == adding:
		s = m.viewAdd()
	case m.mode == review:
		s = m.modal("review › "+plural(m.files(), "file")+" will change",
			[][2]string{{"enter", "write"}, {"esc", "keep editing"}, {"d", "discard"}}, "", m.pg.View())
	case m.mode == pager:
		s = m.modal(m.pgName, [][2]string{{"esc", "back"}, {"↑↓", "scroll"}}, "", m.pg.View())
	case m.view == "builds":
		s = m.viewBuild()
	default:
		s = m.viewBrowse()
	}
	v := tea.NewView(s)
	v.AltScreen = true
	return v
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// viewBrowse is the header, the table and the bottom line.
func (m *Model) viewBrowse() string {
	var lines []string
	lines = append(lines, m.header()...)
	lines = append(lines, titledRule(m.tableTitle(), m.w))
	lines = append(lines, m.tableLines()...)
	lines = append(lines, rule(m.w), m.footer())
	return strings.Join(lines, "\n")
}

// header is four lines: the project on the left, the view's keys on the
// right.
func (m *Model) header() []string {
	info := [][2]string{
		{"File", m.fileName()},
		{"Variants", "-"},
		{"Lock", m.lockState()},
		{"Pending", plural(len(m.pending), "change")},
	}
	if m.ws != nil {
		info[1][1] = strings.Join(m.ws.File.VariantNames(), ", ")
	}
	switch {
	case m.busy != "":
		info[3][1] += " · " + m.busy + "…"
	case m.looking:
		info[3][1] += " · checking for updates…"
	}
	left := make([]string, 4)
	leftW := 0
	for i, kv := range info {
		left[i] = fmt.Sprintf(" %-9s %s", kv[0], kv[1])
		leftW = max(leftW, lipgloss.Width(left[i]))
	}
	leftW = min(leftW, 36, m.w*2/5)
	for i := range left {
		left[i] = ansi.Truncate(left[i], leftW, "…")
	}
	keys := m.viewKeys()
	right := keyColumns(keys, m.w-leftW-2)
	out := make([]string, 4)
	for i := range out {
		out[i] = pad(left[i], leftW) + "  " + right[i]
	}
	return out
}

func (m *Model) fileName() string {
	abs, err := filepath.Abs(m.o.Dir)
	if err != nil {
		return "shale.yml"
	}
	return filepath.Join(filepath.Base(abs), "shale.yml")
}

func (m *Model) lockState() string {
	switch {
	case m.ws == nil:
		return "-"
	case m.err != nil:
		return "refused, see :problems"
	case m.ws.Lock == nil:
		return "none yet"
	}
	var vs []string
	for _, s := range lock.Stale(m.ws.File, m.ws.Lock) {
		if !slices.Contains(vs, s.Variant) {
			vs = append(vs, s.Variant)
		}
	}
	if len(vs) > 0 {
		return "stale (" + strings.Join(vs, ", ") + ")"
	}
	return "current"
}

func (m *Model) viewKeys() [][2]string {
	common := [][2]string{{":", "switch view"}, {"/", "filter"}, {"enter", "details and why"}, {"?", "all keys"}}
	switch m.view {
	case "collections", "python", "system":
		return append(common, [2]string{"a", "add"}, [2]string{"u", "update"}, [2]string{"x", "remove"}, [2]string{"r", "review and write"})
	case "variants":
		return append(common, [2]string{"U", "update all"}, [2]string{"b", "build"}, [2]string{"r", "review and write"})
	}
	return append(common, [2]string{"ctrl+r", "read again"}, [2]string{"b", "build"}, [2]string{"r", "review and write"})
}

// keyColumns lays keys out four to a column, dropping columns that do not
// fit in width (? lists them all).
func keyColumns(keys [][2]string, width int) []string {
	out := make([]string, 4)
	for c := 0; c*4 < len(keys); c++ {
		col := keys[c*4 : min(len(keys), c*4+4)]
		kw, dw := 0, 0
		for _, k := range col {
			kw, dw = max(kw, len(k[0])+2), max(dw, len(k[1]))
		}
		colW := kw + 1 + dw + 2
		if c > 0 {
			colW = kw + 1 + dw
		}
		if lipgloss.Width(out[0])+colW > width && c > 0 {
			break
		}
		for i := range out {
			cell := strings.Repeat(" ", colW)
			if i < len(col) {
				d := col[i][1]
				if room := width - lipgloss.Width(out[i]) - kw - 1; len(d) > room {
					d = ansi.Truncate(d, max(0, room), "…")
				}
				cell = keyStyle.Render(pad("<"+col[i][0]+">", kw)) + " " + pad(d, dw+2)
			}
			out[i] += cell
		}
	}
	return out
}

func (m *Model) tableTitle() string {
	t := m.tbl.title
	if m.filter != "" {
		t += " /" + m.filter
	}
	if _, first, n, mid := m.layout(); n < mid {
		t += fmt.Sprintf(" ‹ columns %d-%d of %d ›", first, first+n-1, mid)
	}
	return t
}

// layout works out column widths. It returns the widths of every column (0
// for hidden), the first middle column shown and how many are shown.
func (m *Model) layout() (widths []int, first, shown, middle int) {
	t := m.tbl
	nc := len(t.cols)
	widths = make([]int, nc)
	natural := make([]int, nc)
	for i, c := range t.cols {
		natural[i] = lipgloss.Width(c)
		for _, r := range t.rows {
			if i < len(r) {
				natural[i] = max(natural[i], lipgloss.Width(r[i]))
			}
		}
	}
	const gap = 2
	avail := m.w - 1
	widths[0] = min(natural[0], 32, avail)
	avail -= widths[0] + gap
	lastMid := nc
	if t.flex {
		lastMid = nc - 1
	}
	nMid := max(0, lastMid-1)
	// How many middle columns fit, from colOff.
	m.colOff = max(0, min(m.colOff, nMid-1))
	fit := func(from int) (n, used int) {
		for i := 1 + from; i < lastMid; i++ {
			w := min(natural[i], 24)
			if used+w+gap > avail {
				break
			}
			used += w + gap
			n++
		}
		return n, used
	}
	// Do not scroll past the point where the last columns are all shown.
	for off := 0; off < m.colOff; off++ {
		if k, _ := fit(off); off+k >= nMid {
			m.colOff = off
			break
		}
	}
	n, used := fit(m.colOff)
	for i := 1 + m.colOff; i < 1+m.colOff+n; i++ {
		widths[i] = min(natural[i], 24)
	}
	if t.flex {
		widths[nc-1] = max(0, min(natural[nc-1], avail-used))
	}
	return widths, m.colOff + 1, n, nMid
}

// tableLines is the column header and the visible rows.
func (m *Model) tableLines() []string {
	widths, _, _, _ := m.layout()
	row := func(cells []string) string {
		var b strings.Builder
		b.WriteString(" ")
		for i, w := range widths {
			if w == 0 || i >= len(cells) {
				continue
			}
			b.WriteString(pad(ansi.Truncate(cells[i], w, "…"), w) + "  ")
		}
		return strings.TrimRight(b.String(), " ")
	}
	body := m.bodyHeight()
	out := []string{hdrStyle.Render(pad(row(m.tbl.cols), m.w))}
	for i := m.offset; i < min(len(m.tbl.rows), m.offset+body); i++ {
		line := pad(row(m.tbl.rows[i]), m.w)
		switch {
		case i == m.cursor:
			line = selStyle.Render(line)
		case m.tbl.dim[i]:
			line = accentFg.Render(line)
		}
		out = append(out, line)
	}
	if len(m.tbl.rows) == 0 {
		msg := " nothing here"
		if m.filter != "" {
			msg = " nothing matches /" + m.filter + " (esc clears it)"
		}
		out = append(out, dimStyle.Render(msg))
	}
	for len(out) < body+1 {
		out = append(out, "")
	}
	return out
}

// footer is where you are, the input being typed, or the status line.
func (m *Model) footer() string {
	switch m.mode {
	case command:
		return " :" + m.input.View()
	case filter:
		return " /" + m.input.View()
	}
	crumb := " " + m.crumb()
	if m.status == "" {
		return crumb
	}
	st := ansi.Truncate(m.status, max(0, m.w-lipgloss.Width(crumb)-3), "…")
	if m.failed {
		st = errStyle.Render(st)
	} else {
		st = accentFg.Render(st)
	}
	return crumb + "   " + st
}

func (m *Model) crumb() string {
	base := m.view
	if m.view == "builds" && m.lastBrowse != "" {
		base = m.lastBrowse + " › build"
	}
	switch m.mode {
	case adding:
		return base + " › add"
	case review:
		return base + " › review"
	case pager:
		return base + " › " + m.pgName
	}
	if m.filter != "" {
		base += " /" + m.filter
	}
	return base
}

// modal is a one-line header (title and keys), a titled rule, the body and the
// bottom line, as the add, review and build frames are drawn.
func (m *Model) modal(title string, keys [][2]string, section, body string) string {
	var k []string
	for _, kv := range keys {
		k = append(k, keyStyle.Render("<"+kv[0]+">")+" "+kv[1])
	}
	right := strings.Join(k, "  ")
	left := " " + title
	if room := m.w - lipgloss.Width(right) - 2; lipgloss.Width(left) > room {
		left = ansi.Truncate(left, max(0, room), "…")
	}
	gapW := max(1, m.w-lipgloss.Width(left)-lipgloss.Width(right)-1)
	head := left + strings.Repeat(" ", gapW) + right
	if lipgloss.Width(head) > m.w {
		head = ansi.Truncate(head, m.w, "")
	}
	lines := []string{head, titledRule(section, m.w)}
	bl := strings.Split(body, "\n")
	h := max(1, m.h-4)
	if len(bl) > h {
		bl = bl[:h]
	}
	for i := range bl {
		bl[i] = ansi.Truncate(bl[i], m.w, "…")
	}
	for len(bl) < h {
		bl = append(bl, "")
	}
	lines = append(lines, bl...)
	lines = append(lines, rule(m.w), m.footer())
	return strings.Join(lines, "\n")
}

func (m *Model) viewAdd() string {
	a := m.add
	var b []string
	b = append(b, "", " "+keyStyle.Render("name")+"  "+m.input.View(), "")
	nameW := 24
	head := " " + pad("VARIANT", nameW)
	b = append(b, hdrStyle.Render(head))
	for i, v := range a.variants {
		box := "[ ]"
		if a.on[i] {
			box = "[x]"
		}
		line := " " + pad(v, nameW) + box
		if i == a.col {
			line = selStyle.Render(pad(line, min(m.w, nameW+8)))
		}
		b = append(b, line)
	}
	b = append(b, "")
	switch {
	case m.busy != "":
		b = append(b, accentFg.Render(" "+m.busy+"…"))
	case a.err != "":
		for _, l := range strings.Split(a.err, "\n") {
			b = append(b, errStyle.Render(ansi.Truncate(" "+l, m.w, "…")))
		}
	default:
		hint := " name, or name@range. With every variant ticked it goes in the shared section."
		if a.kind == "collection" {
			hint = " namespace.name, or namespace.name@range. With every variant ticked it goes in\n the shared section; shale picks the newest release each variant's ansible-core takes."
		}
		for _, l := range strings.Split(hint, "\n") {
			b = append(b, dimStyle.Render(ansi.Truncate(l, m.w, "…")))
		}
	}
	return m.modal("add "+a.kind, [][2]string{{"tab", "variant"}, {"space", "tick"}, {"enter", "add to pending"}, {"esc", "cancel"}},
		"add "+a.kind, strings.Join(b, "\n"))
}

// viewBuild is the build frame: steps with state and time, then the selected
// step's log.
func (m *Model) viewBuild() string {
	keys := [][2]string{{"l", "full log"}, {"s", "stop"}, {"esc", "back, build continues"}}
	b := m.build
	if b == nil {
		opts := app.BuildOptions{}
		plat := app.NativePlatform()
		names := "every variant"
		if m.ws != nil {
			vs, _, _ := opts.Plan(m.ws)
			names = strings.Join(vs, ", ")
		}
		body := fmt.Sprintf("\n No build yet. Press b to build %s for %s\n and test the images, as shale build does. Nothing is pushed.", names, plat)
		return m.modal("build", [][2]string{{"b", "build"}, {"esc", "back"}}, "", body)
	}
	title := "build › " + b.title
	if !b.running {
		keys = [][2]string{{"b", "build again"}, {"l", "full log"}, {"esc", "back"}}
	}
	var lines []string
	for i, st := range b.steps {
		note := ""
		if len(st.log) > 0 && st.state == "running" {
			note = st.log[len(st.log)-1]
		}
		line := fmt.Sprintf(" %s %-22s %-8s %s", mark(st.state), ansi.Truncate(st.name, 22, "…"), st.elapsed(), stateWord(st.state))
		if note != "" {
			line += "  " + note
		}
		line = pad(ansi.Truncate(line, m.w, "…"), m.w)
		if i == b.cursor {
			line = selStyle.Render(line)
		}
		lines = append(lines, line)
	}
	h := max(1, m.h-4)
	logH := h - len(lines) - 1
	if logH > 0 && b.cursor < len(b.steps) {
		st := b.steps[b.cursor]
		lines = append(lines, titledRule("log › "+st.name, m.w))
		start := max(0, len(st.log)-logH)
		for _, l := range st.log[start:] {
			lines = append(lines, dimStyle.Render(ansi.Truncate(" "+l, m.w, "…")))
		}
	}
	return m.modal(title, keys, "steps", strings.Join(lines, "\n"))
}

func mark(state string) string {
	switch state {
	case "ok":
		return accentFg.Render("✓")
	case "running":
		return accentFg.Render("●")
	case "failed", "tests failed", "stopped":
		return errStyle.Render("✗")
	}
	return "○"
}

// stateWord says the state in words when the mark alone is not enough, so
// colour is never the only signal.
func stateWord(state string) string {
	switch state {
	case "failed", "tests failed", "stopped":
		return state
	}
	return ""
}

// pad pads s with spaces to width w (by display width).
func pad(s string, w int) string {
	if n := lipgloss.Width(s); n < w {
		return s + strings.Repeat(" ", w-n)
	}
	return s
}

func rule(w int) string { return dimStyle.Render(strings.Repeat("─", max(0, w))) }

// titledRule is a rule with title in the middle.
func titledRule(title string, w int) string {
	if title == "" {
		return rule(w)
	}
	t := " " + ansi.Truncate(title, max(0, w-6), "…") + " "
	side := max(0, w-lipgloss.Width(t))
	l := side / 2
	return dimStyle.Render(strings.Repeat("─", l)) + hdrStyle.Render(t) + dimStyle.Render(strings.Repeat("─", side-l))
}

// writeTable writes t as aligned columns.
func writeTable(w io.Writer, t app.Table) {
	tw := tabwriter.NewWriter(w, 0, 0, 3, ' ', 0)
	for _, row := range append([][]string{t.Columns}, t.Rows...) {
		fmt.Fprintln(tw, strings.Join(row, "\t"))
	}
	tw.Flush()
}
