package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/ssimpson89/shale/internal/spec"
)

// A search goes only to the displayed server. Selecting a result pre-fills
// the usual add form, which still uses the project's resolution rules.
type searchState struct {
	servers        []spec.GalaxyServer
	server, cursor int
	names          []string
	note           string
	cancel         context.CancelFunc
}

type searchMsg struct {
	state *searchState
	names []string
	err   error
}

func (m *Model) startSearch() {
	if m.view != "collections" {
		m.setError("search Galaxy from :collections")
		return
	}
	if !m.usable() {
		return
	}
	s := &searchState{}
	for _, v := range m.ws.File.VariantNames() {
		r, err := m.ws.File.Merged(v)
		if err != nil {
			m.showError(err)
			return
		}
		for _, srv := range r.Def.Galaxy.Servers {
			if !slices.ContainsFunc(s.servers, func(g spec.GalaxyServer) bool { return srv.URL == g.URL && srv.Name == g.Name }) {
				s.servers = append(s.servers, srv)
			}
		}
	}
	m.search = s
	m.startInput(searching, "")
}

func (m *Model) keySearch(k tea.KeyPressMsg) tea.Cmd {
	s := m.search
	if k.String() == "esc" {
		if s.cancel != nil {
			s.cancel()
		}
		m.search = nil
		m.mode = browse
		return nil
	}
	if s.cancel != nil {
		return nil
	}
	switch k.String() {
	case "tab":
		if len(s.servers) == 1 {
			return nil
		}
		s.server = (s.server + 1) % len(s.servers)
	case "up":
		s.cursor = max(0, s.cursor-1)
		return nil
	case "down":
		s.cursor = max(0, min(len(s.names)-1, s.cursor+1))
		return nil
	case "enter":
		if len(s.names) > 0 {
			m.search = nil
			m.mode = browse
			return m.startAdd(s.names[s.cursor])
		}
		query := strings.TrimSpace(m.input.Value())
		if query == "" {
			s.note = "Enter a keyword."
			return nil
		}
		client := m.s.GalaxyClient(s.servers[s.server])
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		s.cancel = cancel
		s.note = "Searching…  Esc cancels"
		return func() tea.Msg {
			defer cancel()
			names, err := client.Search(ctx, query)
			return searchMsg{s, names, err}
		}
	default:
		old := m.input.Value()
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(k)
		if old == m.input.Value() {
			return cmd
		}
		s.names, s.cursor, s.note = nil, 0, ""
		return cmd
	}
	s.names, s.cursor, s.note = nil, 0, ""
	return nil
}

func (m *Model) viewSearch() string {
	s := m.search
	srv := s.servers[s.server]
	keys := [][2]string{{"enter", "search"}, {"esc", "cancel"}}
	if len(s.names) > 0 {
		keys = [][2]string{{"↑↓", "select"}, {"enter", "use name"}, {"esc", "cancel"}}
	}
	if len(s.servers) > 1 {
		keys = append(keys, [2]string{"tab", "server"})
	}
	lines := []string{" " + srv.Name + "  " + srv.URL, " Keyword  " + m.input.View(), ""}
	if len(s.names) == 0 {
		msg := s.note
		if msg == "" {
			msg = "Search by keyword, or use a on the collections table for an exact name."
		}
		lines = append(lines, " "+msg)
	} else {
		lines = append(lines, fmt.Sprintf(" Result %d of %d on the first page", s.cursor+1, len(s.names)))
		start, end := window(s.cursor, len(s.names), m.h-8)
		for i := start; i < end; i++ {
			line := " " + s.names[i]
			if i == s.cursor {
				line = selStyle.Render(pad(line, m.w))
			}
			lines = append(lines, line)
		}
	}
	return m.modal("Galaxy", keys, "", strings.Join(lines, "\n"))
}
