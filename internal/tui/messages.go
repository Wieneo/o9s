package tui

import (
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// messagesScreen lists every message o9s showed, newest first, with the
// details a toast has no room for: the API's whole message, the request and
// its request ID.
type messagesScreen struct {
	cursor int
	offset int
}

func (s *messagesScreen) crumb() string { return "messages" }
func (s *messagesScreen) busy() bool    { return false }
func (s *messagesScreen) init(*Model) tea.Cmd {
	return nil
}

func (s *messagesScreen) keys() []key.Binding {
	return []key.Binding{keys.Move, key.NewBinding(key.WithKeys("c"), key.WithHelp("c", "copy message")), keys.Back, keys.Quit}
}

// entry i of the screen is m.log[len-1-i]: newest first.
func (s *messagesScreen) entry(m *Model, i int) logEntry { return m.log[len(m.log)-1-i] }

func (s *messagesScreen) update(m *Model, msg tea.Msg) tea.Cmd {
	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return nil
	}
	switch {
	case key.Matches(km, keys.Back):
		return pop
	case key.Matches(km, keys.Up):
		s.cursor = max(0, s.cursor-1)
	case key.Matches(km, keys.Down):
		s.cursor = max(0, min(len(m.log)-1, s.cursor+1))
	case key.Matches(km, keys.Top):
		s.cursor = 0
	case key.Matches(km, keys.Bottom):
		s.cursor = max(0, len(m.log)-1)
	case key.Matches(km, keys.Copy) && s.cursor < len(m.log):
		e := s.entry(m, s.cursor)
		text := e.text
		if e.detail != "" {
			text += "\n\n" + e.detail
		}
		return tea.Batch(tea.SetClipboard(text), m.notify(toastOK, "Copied the message"))
	}
	return nil
}

func (s *messagesScreen) view(m *Model, w, h int) []string {
	th := m.th
	out := []string{" " + th.fg(th.text).Bold(true).Render("Messages") + "  " + th.fg(th.muted).Render("newest first · errors with the API's whole answer"), ""}
	if len(m.log) == 0 {
		return fill(append(out, "  "+th.fg(th.muted).Render("Nothing yet.")), h)
	}
	type item struct {
		text  string
		entry int
	}
	var items []item
	cursorAt := 0
	wrap := lipgloss.NewStyle().Width(max(20, w-16))
	for i := range m.log {
		e := s.entry(m, i)
		icon, c := "•", th.accent
		switch e.level {
		case toastOK:
			icon, c = "✓", th.ok
		case toastWarn:
			icon, c = "!", th.warn
		case toastErr:
			icon, c = "✕", th.bad
		}
		lead := "  "
		if i == s.cursor {
			lead = th.fg(th.accent).Bold(true).Render("▌ ")
			cursorAt = len(items)
		}
		textSt := th.fg(th.text)
		if i == s.cursor {
			textSt = textSt.Bold(true)
		}
		for j, l := range strings.Split(wrap.Render(e.text), "\n") {
			prefix := lead + th.fg(th.muted).Render(e.at.Format("15:04:05")) + " " + th.fg(c).Bold(true).Render(icon) + " "
			if j > 0 {
				prefix = "  " + strings.Repeat(" ", 11)
			}
			items = append(items, item{prefix + textSt.Render(l), i})
		}
		if e.detail != "" {
			for _, l := range strings.Split(wrap.Render(e.detail), "\n") {
				items = append(items, item{"  " + strings.Repeat(" ", 11) + th.fg(th.muted).Render(l), i})
			}
		}
		items = append(items, item{"", i})
	}
	body := max(1, h-len(out))
	if cursorAt < s.offset {
		s.offset = cursorAt
	}
	if cursorAt >= s.offset+body-3 {
		s.offset = max(0, cursorAt-body+4)
	}
	s.offset = max(0, min(s.offset, len(items)-body))
	for _, it := range items[s.offset:min(len(items), s.offset+body)] {
		out = append(out, it.text)
	}
	return fill(out, h)
}
