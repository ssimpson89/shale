package tui

import (
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/ssimpson89/shale/internal/app"
	"github.com/ssimpson89/shale/internal/lock"
	"github.com/ssimpson89/shale/internal/pypi"
)

// Text colours are the terminal's own green and red, which its theme keeps
// readable on a light or a dark background. Only the selected row uses the
// Quantic green, as a background under dark text.
var (
	green    = lipgloss.Green
	red      = lipgloss.Red
	accentFg = lipgloss.NewStyle().Foreground(green)
	keyStyle = lipgloss.NewStyle().Foreground(green).Bold(true)
	selStyle = lipgloss.NewStyle().Background(lipgloss.Color("#16b364")).Foreground(lipgloss.Color("#13161b"))
	dimStyle = lipgloss.NewStyle().Faint(true)
	errStyle = lipgloss.NewStyle().Foreground(red)
	addStyle = lipgloss.NewStyle().Foreground(green)
	delStyle = lipgloss.NewStyle().Foreground(red)
	hdrStyle = lipgloss.NewStyle().Bold(true)
)

const helpText = `Everywhere
  tab/shift+tab  next or previous view
  :            switch view; type the start of a name, tab completes it
               collections, python, system, variants, problems, builds
  /            filter the rows; esc clears the filter
  ?            this list
  q            quit (asks again when changes are pending or a build runs)
  ctrl+c       quit at once
  ctrl+r       read shale.yml and shale.lock again (after writing or discarding edits)

Tables
  up/down j/k  move           pgup/pgdown  page          g/G  first/last
  left/right   scroll the variant columns when they do not all fit
  enter        details: what asked for it, in which variant, newer releases

Changing (collections, python, system)
  a            add: name or name@range; tab picks a variant, space ticks it
  s            search Galaxy from collections. Enter opens the add form.
  e            edit a declared range. Tab selects the declaration to change.
  x            remove the selected entry; faint rows are dependencies, which
               go when what pulls them in goes
  u            update the selected entry to the newest version shale.yml allows
  U            update everything, rpm errata included
               x, u and U again take the change back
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
	rows  []row
	flex  bool
}

type row struct {
	cells   []string
	key     string // the name the row acts on
	pending bool   // a pending add, not in shale.yml yet
	dep     bool   // pulled in by something else, not named in shale.yml
}

// refresh rebuilds the table for the current view and keeps the cursor in it.
func (m *Model) refresh() {
	m.tbl = m.buildTable()
	if f := strings.ToLower(m.filter); f != "" {
		m.tbl.rows = slices.DeleteFunc(m.tbl.rows, func(r row) bool {
			return !strings.Contains(strings.ToLower(strings.Join(r.cells, " ")), f)
		})
	}
	if m.jump != "" {
		if i := slices.IndexFunc(m.tbl.rows, func(r row) bool { return r.key == m.jump }); i >= 0 {
			m.cursor = i
		}
		m.jump = ""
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
	m.layout() // clamps colOff, so View changes nothing
}

func (m *Model) buildTable() table {
	t := table{title: m.view}
	add := func(key string, cells ...string) *row {
		t.rows = append(t.rows, row{cells: cells, key: key})
		return &t.rows[len(t.rows)-1]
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
		kind := kinds[m.view]
		direct := m.direct(kind)
		seen := map[string]bool{}
		for _, r := range o.Packages.Rows {
			if r[0] != m.view {
				continue
			}
			seen[r[1]] = true
			key := r[1]
			if m.view == "python" {
				key = pypi.NormalizeName(key)
			}
			add(r[1], append(slices.Clone(r[1:]), m.note(kind, r[1]))...).dep = !direct[key]
		}
		// Pending adds of something not there yet get a row of their own.
		for _, e := range m.pending {
			if e.Op != "add" || kind != e.Entry.Kind || seen[e.Entry.Name] {
				continue
			}
			seen[e.Entry.Name] = true
			cells := []string{e.Entry.Name}
			for _, v := range variants {
				c := "-"
				if m.addsTo(kind, e.Entry.Name, strings.ToLower(v)) {
					c = "new"
				}
				cells = append(cells, c)
			}
			add(e.Entry.Name, append(cells, m.note(kind, e.Entry.Name))...).pending = true
		}
	case "variants":
		t.cols, t.flex = []string{"VARIANT", "ANSIBLE CORE", "PLATFORMS", "BASE"}, true
		if m.ws == nil {
			return t
		}
		if o, err := app.Show(m.ws, ""); err == nil {
			for _, r := range o.Variants.Rows {
				add(r[0], r[0], r[2], r[3], r[1])
			}
		}
	case "problems":
		t.cols, t.flex = []string{"CHECK", "WHERE", "PROBLEM"}, true
		if m.err != nil {
			file := "shale.yml"
			if m.ws != nil {
				file = "shale.lock"
			}
			for _, l := range strings.Split(strings.TrimSpace(m.err.Error()), "\n") {
				add("error", file, "", strings.TrimSpace(l))
			}
		}
		if m.ws != nil {
			for _, st := range app.CheckSteps(m.ws) {
				if st.Name == "shale.lock" && m.err != nil {
					continue
				}
				if len(st.Findings) == 0 {
					add("check", st.Name, "", "ok")
				}
				for _, f := range st.Findings {
					add("check", st.Name, f.Path, f.Message)
				}
			}
		}
		bad := 0
		for _, r := range t.rows {
			if r.cells[2] != "ok" {
				bad++
			}
		}
		t.title = fmt.Sprintf("problems (%d)", bad)
		return t
	}
	t.title = fmt.Sprintf("%s (%d)", m.view, len(t.rows))
	return t
}

// addsTo says whether a pending add puts name of kind in variant.
func (m *Model) addsTo(kind, name, variant string) bool {
	return slices.ContainsFunc(m.pending, func(e app.Edit) bool {
		return e.Op == "add" && e.Entry.Kind == kind && e.Entry.Name == name && (e.Variant == "" || e.Variant == variant)
	})
}

// direct is the names of kind (Python ones normalized) that shale.yml itself
// lists in any variant. The other rows are dependencies.
func (m *Model) direct(kind string) map[string]bool {
	out := map[string]bool{}
	if kind == "python" {
		out["ansible-core"], out["ansible-runner"] = true, true
	}
	for _, v := range m.ws.File.VariantNames() {
		r, err := m.ws.File.Merged(v)
		if err != nil {
			continue
		}
		switch kind {
		case "collection":
			for n := range r.Def.Collections {
				out[n] = true
			}
		case "python":
			for n := range r.Def.Python.Packages {
				out[pypi.NormalizeName(n)] = true
			}
		case "system":
			for _, p := range r.Def.System.Runtime {
				out[p.Name] = true
			}
			for _, n := range r.Def.System.Compile {
				out[n] = true
			}
		}
	}
	return out
}

// note is the NOTE column: pending changes first, then the newest release
// shale.yml keeps out (enter shows the whole story). Adds and removes count
// for name of kind only; updates go by name.
func (m *Model) note(kind, name string) string {
	var parts []string
	for _, e := range m.pending {
		if e.Entry.Name == name && (e.Op == "update" || e.Entry.Kind == kind) && !slices.Contains(parts, "pending "+e.Op) {
			parts = append(parts, "pending "+e.Op)
		}
	}
	if h := m.held[name]; len(h) > 0 {
		var newer []string
		for _, l := range h {
			v, rest, _ := strings.Cut(l, ": ") // "<variant>: <version> available; ..."
			if ver, _, ok := strings.Cut(rest, " available"); ok {
				newer = append(newer, v+" "+ver)
			} else if ver, _, ok := strings.Cut(l, " available"); ok {
				newer = append(newer, ver)
			}
		}
		if len(newer) > 0 {
			parts = append(parts, "newer: "+strings.Join(newer, ", "))
		}
	}
	return strings.Join(parts, "; ")
}

// bodyHeight is how many rows the browse table shows.
func (m *Model) bodyHeight() int { return max(1, m.h-8) }

// View draws the screen.
func (m *Model) View() tea.View {
	var s string
	switch {
	case m.mode == searching:
		s = m.viewSearch()
	case m.mode == adding && len(m.add.ranges) > 0:
		s = m.viewRange()
	case m.mode == adding:
		s = m.viewAdd()
	case m.mode == review:
		s = m.modal("review: "+plural(m.files(), "file")+" will change",
			[][2]string{{"enter", "write"}, {"esc", "keep editing"}, {"d", "discard"}}, "", m.pg.View())
	case m.mode == pager:
		title := m.pgName
		if m.pg.TotalLineCount() > m.pg.Height() {
			title += fmt.Sprintf(" · %d%%", int(m.pg.ScrollPercent()*100))
		}
		s = m.modal(title, [][2]string{{"esc", "back"}, {"↑↓", "scroll"}}, "", m.pg.View())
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
		out[i] = ansi.Truncate(pad(left[i], leftW)+"  "+right[i], m.w, "")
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
	if _, first, n, mid := m.layout(); n > 0 && n < mid {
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
	if nc == 0 {
		return widths, 0, 0, 0
	}
	natural := make([]int, nc)
	for i, c := range t.cols {
		natural[i] = lipgloss.Width(c)
		for _, r := range t.rows {
			if i < len(r.cells) {
				natural[i] = max(natural[i], lipgloss.Width(r.cells[i]))
			}
		}
	}
	const gap = 2
	avail := m.w - 1
	lastMid := nc
	if t.flex {
		lastMid = nc - 1
	}
	nMid := max(0, lastMid-1)
	// The first column takes its full width when the rest still fit beside
	// it, with room for most of a note; else 32.
	rest := 0
	for i := 1; i < lastMid; i++ {
		rest += min(natural[i], 24) + gap
	}
	if t.flex {
		rest += min(natural[nc-1], 28) + gap
	}
	widths[0] = min(natural[0], max(32, avail-rest), avail)
	avail -= widths[0] + gap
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
	cellLine := func(cells []string) string {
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
	out := []string{hdrStyle.Render(pad(cellLine(m.tbl.cols), m.w))}
	for i := m.offset; i < min(len(m.tbl.rows), m.offset+body); i++ {
		r := m.tbl.rows[i]
		line := pad(cellLine(r.cells), m.w)
		switch {
		case i == m.cursor:
			line = selStyle.Render(line)
		case r.pending:
			line = accentFg.Render(line)
		case r.dep:
			line = dimStyle.Render(line)
		}
		out = append(out, line)
	}
	if len(m.tbl.rows) == 0 {
		msg := " nothing here"
		if m.filter != "" {
			msg = " nothing matches /" + m.filter + " (esc clears it)"
		}
		if m.filter == "" && kinds[m.view] != "" && m.ws != nil {
			msg = " Press a to add a " + kinds[m.view]
			if m.view != "collections" {
				msg += " package"
			}
		}
		out = append(out, dimStyle.Render(ansi.Truncate(msg, m.w, "…")))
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
	line := " " + m.crumb()
	act := m.activity()
	if act == "" && m.status == "" && m.mode == browse && m.view != "builds" {
		act = "tab views   b build   q quit"
		if m.view == "python" || m.view == "collections" {
			act = "e range   " + act
		}
		if m.view == "collections" {
			act = "s search   " + act
		}
	}
	if m.status != "" {
		room := m.w - lipgloss.Width(line) - 3
		if act != "" {
			room -= lipgloss.Width(act) + 2
		}
		st := ansi.Truncate(m.status, max(0, room), "…")
		if m.failed {
			st = errStyle.Render(st)
		} else {
			st = accentFg.Render(st)
		}
		line += "   " + st
	}
	if act != "" {
		line = pad(line, m.w-lipgloss.Width(act)-1) + dimStyle.Render(act)
	}
	return ansi.Truncate(line, m.w, "…")
}

// activity says what runs in the background, for the right of the bottom
// line.
func (m *Model) activity() string {
	switch {
	case m.busy != "":
		return fmt.Sprintf("%s… %ds", m.busy, int(time.Since(m.busySince).Seconds()))
	case m.build != nil && m.build.running && m.view != "builds":
		return "building…"
	case m.looking:
		return "looking for newer releases…"
	}
	return ""
}

func (m *Model) crumb() string {
	base := m.view
	if m.view == "builds" && m.lastBrowse != "" {
		base = m.lastBrowse + " › build"
	}
	switch m.mode {
	case searching:
		return base + " › search"
	case adding:
		if len(m.add.ranges) > 0 {
			return base + " › edit range"
		}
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

func (m *Model) viewRange() string {
	a := m.add
	edit := a.ranges[a.col]
	scope := "shared"
	if edit.Variant != "" {
		scope = "variant " + edit.Variant
	}
	keys := [][2]string{{"enter", "stage"}, {"esc", "cancel"}}
	if len(a.ranges) > 1 {
		scope += fmt.Sprintf(" (%d/%d)", a.col+1, len(a.ranges))
		keys = append([][2]string{{"tab", "scope"}}, keys...)
	}
	body := []string{" " + edit.Entry.Name, " Editing " + scope, "", " Range  " + m.input.View(), ""}
	switch {
	case m.busy != "":
		body = append(body, " "+m.activity())
	case a.err != "":
		body = append(body, errStyle.Render(" "+a.err))
	default:
		body = append(body, " Use a range such as >=1.0,<2 or clear it to accept any version.", " Enter stages only the displayed declaration.")
	}
	return m.modal("edit range", keys, "", strings.Join(body, "\n"))
}

func (m *Model) viewAdd() string {
	a := m.add
	var tail []string
	switch {
	case m.busy != "":
		tail = append(tail, accentFg.Render(" "+m.activity()+"  (esc cancels)"))
	case a.err != "":
		for _, l := range strings.Split(a.err, "\n") {
			tail = append(tail, errStyle.Render(ansi.Truncate(" "+l, m.w, "…")))
		}
	default:
		hint := []string{" Type name or name@range."}
		if a.kind == "collection" {
			hint = []string{" Type namespace.name or namespace.name@range. Without a range shale picks", " the newest release each variant's ansible-core takes."}
		}
		hint = append(hint, " Select all variants to edit the shared section.")
		for _, l := range hint {
			tail = append(tail, dimStyle.Render(ansi.Truncate(l, m.w, "…")))
		}
	}
	b := []string{"", " " + keyStyle.Render("name") + "  " + m.input.View(), ""}
	nameW := 24
	// The variants scroll with the cursor in whatever the name, the header
	// and the lines under them leave.
	from, to := window(a.col, len(a.variants), m.h-4-5-len(tail))
	head := " " + pad("VARIANT", nameW)
	if to-from < len(a.variants) {
		head += fmt.Sprintf("%d-%d of %d", from+1, to, len(a.variants))
	}
	b = append(b, hdrStyle.Render(head))
	for i := from; i < to; i++ {
		box := "[ ]"
		if a.on[i] {
			box = "[x]"
		}
		line := " " + pad(a.variants[i], nameW) + box
		if i == a.col {
			line = selStyle.Render(pad(line, min(m.w, nameW+8)))
		}
		b = append(b, line)
	}
	b = append(b, "")
	b = append(b, tail...)
	return m.modal("add "+a.kind, [][2]string{{"tab", "variant"}, {"space", "tick"}, {"enter", "add"}, {"esc", "cancel"}},
		"", strings.Join(b, "\n"))
}

// viewBuild is the build frame: steps with state and time, then the selected
// step's log.
func (m *Model) viewBuild() string {
	keys := [][2]string{{"l", "full log"}, {"s", "stop"}, {"esc", "back"}}
	b := m.build
	if b == nil {
		opts := app.BuildOptions{}
		plat := app.NativePlatform()
		names := "every variant"
		if m.ws != nil {
			if err := opts.Check(m.ws); err != nil {
				return m.modal("build", [][2]string{{"esc", "back"}}, "", err.Error())
			}
			names = strings.Join(m.ws.File.VariantNames(), ", ")
		}
		body := fmt.Sprintf("\n No build yet. Press b to build %s for %s\n and test the images, as shale build does. Nothing is pushed.", names, plat)
		return m.modal("build", [][2]string{{"b", "build"}, {"esc", "back"}}, "", body)
	}
	title := "build › " + b.title
	if !b.running {
		keys = [][2]string{{"b", "rebuild"}, {"l", "full log"}, {"esc", "back"}}
	}
	// The steps scroll with the cursor in at most half the frame when they do
	// not all fit, so the selected step's log always has room.
	h := max(1, m.h-4)
	size := len(b.steps)
	if size > h/2 {
		size = max(1, h/2)
	}
	from, to := window(b.cursor, len(b.steps), size)
	section := "steps"
	if to-from < len(b.steps) {
		section = fmt.Sprintf("steps %d-%d of %d", from+1, to, len(b.steps))
	}
	var lines []string
	for i := from; i < to; i++ {
		st := b.steps[i]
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
	logH := h - len(lines) - 1
	if logH > 0 && b.cursor < len(b.steps) {
		st := b.steps[b.cursor]
		lines = append(lines, titledRule("log › "+st.name, m.w))
		start := max(0, len(st.log)-logH)
		for _, l := range st.log[start:] {
			lines = append(lines, dimStyle.Render(ansi.Truncate(" "+l, m.w, "…")))
		}
	}
	return m.modal(title, keys, section, strings.Join(lines, "\n"))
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
	case "failed", "tests failed", "stopped", "not run":
		return state
	}
	return ""
}

// window is the part [from, to) of n rows that shows in size lines, with
// cursor in the middle when it can be.
func window(cursor, n, size int) (from, to int) {
	size = max(1, min(size, n))
	from = max(0, min(cursor-size/2, n-size))
	return from, min(n, from+size)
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
