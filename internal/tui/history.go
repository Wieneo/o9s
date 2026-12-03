package tui

import (
	"context"
	"fmt"
	"image/color"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/Wieneo/o9s/internal/resource"
)

// historyScreen lists a server's Nova instance actions – who did what and
// when – and expands an action into the steps nova-compute ran.
type historyScreen struct {
	srv      resource.Resource
	rows     []resource.HistoryEntry
	err      error
	loading  bool
	loaded   bool
	cursor   int
	offset   int
	open     map[string]bool // expanded request IDs
	events   map[string][]resource.HistoryEvent
	eventErr map[string]error
}

type historyMsg struct {
	screen *historyScreen
	rows   []resource.HistoryEntry
	err    error
}

type historyEventsMsg struct {
	screen    *historyScreen
	requestID string
	events    []resource.HistoryEvent
	err       error
}

func newHistory(srv resource.Resource) *historyScreen {
	return &historyScreen{srv: srv, open: map[string]bool{}, events: map[string][]resource.HistoryEvent{}, eventErr: map[string]error{}}
}

func (h *historyScreen) crumb() string { return "history" }
func (h *historyScreen) busy() bool    { return h.loading }
func (h *historyScreen) keys() []key.Binding {
	return []key.Binding{keys.Move,
		key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "steps")),
		key.NewBinding(key.WithKeys("c"), key.WithHelp("c", "copy request ID")),
		keys.Back, keys.Refresh, keys.Quit}
}

func (h *historyScreen) init(m *Model) tea.Cmd { return h.fetch(m) }

func (h *historyScreen) fetch(m *Model) tea.Cmd {
	h.loading = true
	sess, srv := m.sess, h.srv
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		rows, err := resource.ServerHistory(ctx, sess, srv)
		return historyMsg{h, rows, err}
	}
}

func (h *historyScreen) fetchEvents(m *Model, requestID string) tea.Cmd {
	sess, id := m.sess, h.srv.ID
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		evs, err := resource.ServerHistoryEvents(ctx, sess, id, requestID)
		return historyEventsMsg{h, requestID, evs, err}
	}
}

func (h *historyScreen) update(m *Model, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case historyMsg:
		if msg.screen == h {
			h.loading, h.loaded, h.rows, h.err = false, true, msg.rows, msg.err
			clear(h.events) // steps of running actions may have changed
			var cmds []tea.Cmd
			for id := range h.open {
				cmds = append(cmds, h.fetchEvents(m, id))
			}
			return tea.Batch(cmds...)
		}
	case historyEventsMsg:
		if msg.screen == h {
			h.events[msg.requestID], h.eventErr[msg.requestID] = msg.events, msg.err
		}
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, keys.Back):
			return pop
		case key.Matches(msg, keys.Refresh):
			return h.fetch(m)
		case key.Matches(msg, keys.Up):
			h.cursor = max(0, h.cursor-1)
		case key.Matches(msg, keys.Down):
			h.cursor = max(0, min(len(h.rows)-1, h.cursor+1))
		case key.Matches(msg, keys.Top):
			h.cursor = 0
		case key.Matches(msg, keys.Bottom):
			h.cursor = max(0, len(h.rows)-1)
		case msg.String() == "enter" || msg.String() == "right" || msg.String() == "left":
			if h.cursor >= len(h.rows) {
				return nil
			}
			id := h.rows[h.cursor].RequestID
			switch {
			case h.open[id] || msg.String() == "left":
				delete(h.open, id)
			default:
				h.open[id] = true
				if _, ok := h.events[id]; !ok {
					return h.fetchEvents(m, id)
				}
			}
		case key.Matches(msg, keys.Copy) && h.cursor < len(h.rows):
			id := h.rows[h.cursor].RequestID
			return tea.Batch(tea.SetClipboard(id), m.notify(toastOK, "Copied request ID "+id))
		}
	}
	return nil
}

// actor names the acting user: "oncall", "admin (service)" or a short ID.
func actor(e resource.HistoryEntry) string {
	who := e.User
	if who == "" {
		who = resource.Short(e.UserID) + "…"
	}
	if e.Project != "" {
		who += " (" + e.Project + ")"
	}
	return who
}

func (h *historyScreen) view(m *Model, w, height int) []string {
	th := m.th
	summary := ""
	switch {
	case h.err != nil:
		summary = th.fg(th.bad).Render("✕ " + resource.ShortError(h.err))
	case !h.loaded:
		summary = m.spin.View() + th.fg(th.muted).Render(" loading instance actions…")
	default:
		failed := 0
		for _, e := range h.rows {
			if e.Failed {
				failed++
			}
		}
		summary = th.fg(th.muted).Render(fmt.Sprintf("%d actions", len(h.rows)))
		if failed > 0 {
			summary += th.fg(th.bad).Render(fmt.Sprintf(" · %d failed", failed))
		}
		if h.loading {
			summary += " " + m.spin.View()
		}
	}
	out := []string{th.title("History", resource.KindServer, label(h.srv)) + "    " + summary, ""}
	if !h.loaded || h.err != nil {
		return fill(out, height)
	}
	if len(h.rows) == 0 {
		return fill(append(out, "  "+th.fg(th.muted).Render("Nova has no actions recorded for this server.")), height)
	}

	// Widths of the columns.
	wAction, wWho := len("ACTION"), len("BY")
	for _, e := range h.rows {
		wAction, wWho = max(wAction, len(e.Action)), max(wWho, len(actor(e)))
	}
	wAction, wWho = min(wAction, 24), min(wWho, 32)
	const wWhen = 16 + 2 + 8 // date + age
	header := line{{"    " + padRight("WHEN", wWhen) + "  " + padRight("ACTION", wAction) + "  " + padRight("BY", wWho) + "  REQUEST", th.fg(th.muted).Bold(true)}}
	out = append(out, header.render(w, nil))

	// Flatten rows and expanded steps; keep the cursor's row in view.
	type item struct {
		l   line
		row int
	}
	var items []item
	cursorAt := 0
	for i, e := range h.rows {
		sel := i == h.cursor
		var l line
		if sel {
			l.add("▌ ", th.fg(th.accent).Bold(true))
			cursorAt = len(items)
		} else {
			l.add("  ", th.fg(th.text))
		}
		status := "Success"
		if e.Failed {
			status = "ERROR"
		}
		c, dot := th.status(status)
		l.add(dot+" ", th.fg(c))
		when := e.Start.Local().Format("2006-01-02 15:04")
		l.add(padRight(when, 16)+"  ", th.fg(th.text))
		l.add(padRight(resource.Age(e.Start), 8)+"  ", th.fg(th.muted))
		actSt := th.fg(th.text).Bold(true)
		if sel {
			actSt = th.fg(th.accent).Bold(true)
		}
		if e.Failed {
			actSt = th.fg(th.bad).Bold(true)
		}
		l.add(padRight(truncate(e.Action, wAction), wAction)+"  ", actSt)
		l.add(padRight(truncate(actor(e), wWho), wWho)+"  ", th.fg(th.text))
		l.add(e.RequestID, th.fg(th.faint))
		if e.Failed && e.Message != "" && e.Message != "Error" {
			l.add("  "+e.Message, th.fg(th.bad))
		}
		items = append(items, item{l, i})
		if !h.open[e.RequestID] {
			continue
		}
		evs, loaded := h.events[e.RequestID]
		indent := strings.Repeat(" ", 6)
		switch {
		case h.eventErr[e.RequestID] != nil:
			items = append(items, item{line{{indent + "✕ " + resource.ShortError(h.eventErr[e.RequestID]), th.fg(th.bad)}}, i})
		case !loaded:
			items = append(items, item{line{{indent + m.spin.View() + " loading steps…", th.fg(th.muted)}}, i})
		case len(evs) == 0:
			items = append(items, item{line{{indent + "no steps recorded", th.fg(th.muted)}}, i})
		}
		for _, ev := range evs {
			c, mark := th.fg(th.ok), "✓"
			switch ev.Result {
			case "Success":
			case "":
				c, mark = th.fg(th.pending), "…"
			default:
				c, mark = th.fg(th.bad), "✕"
			}
			el := line{{indent + mark + " ", c}, {padRight(ev.Name, 44) + "  ", th.fg(th.text)}}
			span := ev.Start.Local().Format("15:04:05")
			if !ev.Finish.IsZero() {
				span += " – " + ev.Finish.Local().Format("15:04:05") + fmt.Sprintf(" (%s)", ev.Finish.Sub(ev.Start).Round(time.Second))
			}
			el.add(padRight(span, 30)+"  ", th.fg(th.muted))
			if ev.Host != "" {
				el.add(ev.Host+"  ", th.fg(th.compute))
			}
			if ev.Result != "Success" && ev.Result != "" {
				el.add(ev.Result, c.Bold(true))
			}
			items = append(items, item{el, i})
			if tb := lastLine(ev.Traceback); tb != "" {
				items = append(items, item{line{{indent + "    " + tb, th.fg(th.bad)}}, i})
			}
		}
	}
	body := max(1, height-len(out))
	if cursorAt < h.offset {
		h.offset = cursorAt
	}
	if cursorAt >= h.offset+body {
		h.offset = cursorAt - body + 1
	}
	h.offset = max(0, min(h.offset, len(items)-body))
	for _, it := range items[h.offset:min(len(items), h.offset+body)] {
		var bg color.Color
		if it.row == h.cursor && it.l[0].text == "▌ " { // the action row, not its steps
			bg = th.selBG
		}
		out = append(out, it.l.render(w, bg))
	}
	return fill(out, height)
}

// lastLine is the last non-empty line of a traceback: the exception.
func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

func truncate(s string, n int) string {
	if len([]rune(s)) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}
