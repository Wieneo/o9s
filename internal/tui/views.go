package tui

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"

	"github.com/Wieneo/o9s/internal/resource"
)

// healthScreen shows Octavia's status tree of a load balancer: listeners →
// pools → health monitor and members, refreshed while it is open.
type healthScreen struct {
	lb      resource.Resource
	tree    resource.StatusNode
	err     error
	loading bool
	loaded  bool
}

type healthMsg struct {
	screen *healthScreen
	tree   resource.StatusNode
	err    error
}

type healthTick struct{ screen *healthScreen }

func newHealth(lb resource.Resource) *healthScreen { return &healthScreen{lb: lb} }

func (h *healthScreen) crumb() string { return "health" }
func (h *healthScreen) busy() bool    { return h.loading }
func (h *healthScreen) keys() []key.Binding {
	return []key.Binding{keys.Back, keys.Refresh, keys.Quit}
}

func (h *healthScreen) init(m *Model) tea.Cmd { return h.fetch(m) }

func (h *healthScreen) fetch(m *Model) tea.Cmd {
	h.loading = true
	sess, id := m.sess, h.lb.ID
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		tree, err := resource.LoadBalancerStatus(ctx, sess, id)
		return healthMsg{h, tree, err}
	}
}

func (h *healthScreen) update(m *Model, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case healthMsg:
		if msg.screen != h {
			return nil
		}
		h.loading, h.loaded, h.tree, h.err = false, true, msg.tree, msg.err
		if m.opts.Refresh > 0 {
			return tea.Tick(5*time.Second, func(time.Time) tea.Msg { return healthTick{h} })
		}
	case healthTick:
		if msg.screen == h && m.top() == h {
			return h.fetch(m)
		}
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, keys.Back):
			return pop
		case key.Matches(msg, keys.Refresh):
			return h.fetch(m)
		}
	}
	return nil
}

func (h *healthScreen) view(m *Model, w, height int) []string {
	th := m.th
	summary := ""
	switch {
	case h.err != nil:
		summary = th.fg(th.bad).Render("✕ " + resource.ShortError(h.err))
	case !h.loaded:
		summary = m.spin.View() + th.fg(th.muted).Render(" loading status…")
	case h.tree.Problems() == 0:
		summary = th.fg(th.ok).Render("✓ everything ACTIVE/ONLINE")
	default:
		summary = th.fg(th.bad).Bold(true).Render(fmt.Sprintf("%d not ACTIVE/ONLINE", h.tree.Problems()))
	}
	out := []string{th.title("Health", resource.KindLoadBalancer, label(h.lb)) + "    " + summary, ""}
	if h.loaded && h.err == nil {
		var walk func(n resource.StatusNode, prefix string, last, root bool)
		walk = func(n resource.StatusNode, prefix string, last, root bool) {
			conn, child := "", ""
			if !root {
				conn, child = "├─ ", prefix+"│  "
				if last {
					conn, child = "└─ ", prefix+"   "
				}
			}
			c, dot := th.status(n.Status())
			l := line{{"  " + prefix + conn, th.fg(th.border)}, {dot + " ", th.fg(c)},
				{kindLabel(n.Kind) + " ", th.fg(th.kindColor(n.Kind))}, {nameOrShort(n.Name, n.ID), th.fg(th.text).Bold(true)}, {"  ", th.fg(th.text)}}
			l.addSeg(th.pill(n.Prov))
			if n.Oper != "" {
				l.add(" ", th.fg(th.text))
				l.addSeg(th.pill(n.Oper))
			}
			if n.Detail != "" {
				l.add("  "+n.Detail, th.fg(th.muted))
			}
			out = append(out, l.render(w, nil))
			for i, ch := range n.Children {
				walk(ch, child, i == len(n.Children)-1, false)
			}
		}
		walk(h.tree, "", true, true)
	}
	return fill(out, height)
}

func nameOrShort(name, id string) string {
	if name != "" {
		return name
	}
	return resource.Short(id) + "…"
}

// consoleScreen shows a server's console output and follows it.
type consoleScreen struct {
	srv     resource.Resource
	vp      viewport.Model
	follow  bool // stay at the end as new output arrives
	loading bool
	loaded  bool
	err     error
}

type consoleMsg struct {
	screen *consoleScreen
	out    string
	err    error
}

type consoleTick struct{ screen *consoleScreen }

func newConsole(srv resource.Resource) *consoleScreen {
	return &consoleScreen{srv: srv, vp: viewport.New(), follow: true}
}

func (c *consoleScreen) crumb() string { return "console" }
func (c *consoleScreen) busy() bool    { return c.loading }
func (c *consoleScreen) keys() []key.Binding {
	return []key.Binding{keys.Move, keys.PgUp, keys.PgDown, keys.Back, keys.Refresh, keys.Quit}
}

func (c *consoleScreen) init(m *Model) tea.Cmd { return c.fetch(m) }

func (c *consoleScreen) fetch(m *Model) tea.Cmd {
	c.loading = true
	sess, srv := m.sess, c.srv
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		out, err := resource.SpecFor(srv.Kind).Logs(ctx, sess, srv)
		return consoleMsg{c, out, err}
	}
}

var ansiRe = regexp.MustCompile(`\x1b(\[[0-9;?]*[ -/]*[@-~]|\][^\a]*(\a|\x1b\\)|[@-Z\\-_])`)

func (c *consoleScreen) update(m *Model, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case consoleMsg:
		if msg.screen != c {
			return nil
		}
		c.loading, c.loaded, c.err = false, true, msg.err
		if msg.err == nil {
			c.vp.SetContent(strings.ReplaceAll(ansiRe.ReplaceAllString(msg.out, ""), "\r", ""))
		}
		if m.opts.Refresh > 0 {
			return tea.Tick(5*time.Second, func(time.Time) tea.Msg { return consoleTick{c} })
		}
	case consoleTick:
		if msg.screen == c && m.top() == c {
			return c.fetch(m)
		}
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, keys.Back):
			return pop
		case key.Matches(msg, keys.Refresh):
			return c.fetch(m)
		}
		var cmd tea.Cmd
		c.vp, cmd = c.vp.Update(msg)
		c.follow = c.vp.AtBottom() // scrolling up pauses following
		return cmd
	}
	return nil
}

func (c *consoleScreen) view(m *Model, w, h int) []string {
	th := m.th
	status := ""
	switch {
	case c.err != nil:
		status = th.fg(th.bad).Render("✕ " + resource.ShortError(c.err))
	case !c.loaded:
		status = m.spin.View() + th.fg(th.muted).Render(" loading console output…")
	case c.loading:
		status = m.spin.View()
	}
	out := []string{th.title("Console", resource.KindServer, label(c.srv)) + "    " + status, ""}
	c.vp.SetWidth(w - 2)
	c.vp.SetHeight(max(1, h-2))
	if c.follow {
		c.vp.GotoBottom()
	}
	for _, l := range strings.Split(c.vp.View(), "\n") {
		out = append(out, " "+th.fg(th.text).Render(l))
	}
	return fill(out, h)
}
