package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/Wieneo/o9s/internal/cloud"
	"github.com/Wieneo/o9s/internal/resource"
)

// Options configure the prototype.
type Options struct {
	ReadOnly bool          // actions are disabled; deletes become dry runs
	Refresh  time.Duration // table auto-refresh; 0 disables it
	ToastTTL time.Duration // how long notifications stay; 0 keeps them until the next one
}

type toastLevel int

const (
	toastInfo toastLevel = iota
	toastOK
	toastWarn
	toastErr
)

type toast struct {
	level toastLevel
	text  string
	seq   int
}

type toastExpired struct{ seq int }

// screen is one view on the navigation stack. Async results are delivered
// to every screen (each ignores what is not its own); keys go to the top.
type screen interface {
	init(m *Model) tea.Cmd
	update(m *Model, msg tea.Msg) tea.Cmd
	view(m *Model, w, h int) []string
	crumb() string
	keys() []key.Binding
	busy() bool
}

type pushMsg struct{ s screen }
type popMsg struct{}

func push(s screen) tea.Cmd { return func() tea.Msg { return pushMsg{s} } }
func pop() tea.Msg          { return popMsg{} }

// Model is the Bubble Tea model.
type Model struct {
	sess     *cloud.Session
	opts     Options
	th       theme
	w, h     int
	stack    []screen
	spin     spinner.Model
	spinning bool
	help     help.Model
	fullHelp bool // "?" shows every key
	typing   bool // a text input has focus: single-letter keys go to it
	toast    *toast
	toastSeq int
	modal    modal      // menu, dialog or form over the current screen
	log      []logEntry // every message shown, for ! (newest last)
}

// logEntry is a message as shown, with the details that did not fit.
type logEntry struct {
	at     time.Time
	level  toastLevel
	text   string
	detail string
}

var (
	keyDismiss  = key.NewBinding(key.WithKeys("x"), key.WithHelp("x", "dismiss error"))
	keyMessages = key.NewBinding(key.WithKeys("!"), key.WithHelp("!", "messages"))
)

// notify shows a toast in the top-right corner.
func (m *Model) notify(level toastLevel, text string) tea.Cmd { return m.report(level, text, "") }

// failed reports an error with its details (see resource.ErrorDetail).
func (m *Model) failed(what string, err error) tea.Cmd {
	return m.report(toastErr, what+": "+resource.ShortError(err), resource.ErrorDetail(err))
}

// report shows a toast and keeps it in the message log. Errors stay until
// dismissed (x) or replaced; everything else fades.
func (m *Model) report(level toastLevel, text, detail string) tea.Cmd {
	m.log = append(m.log, logEntry{time.Now(), level, text, detail})
	if len(m.log) > 200 {
		m.log = m.log[len(m.log)-200:]
	}
	m.toastSeq++
	m.toast = &toast{level, text, m.toastSeq}
	if m.opts.ToastTTL <= 0 || level == toastErr {
		return nil
	}
	seq := m.toastSeq
	return tea.Tick(m.opts.ToastTTL, func(time.Time) tea.Msg { return toastExpired{seq} })
}

// New builds the prototype for a session.
func New(s *cloud.Session, opts Options) *Model {
	m := &Model{sess: s, opts: opts, help: help.New()}
	m.spin = spinner.New(spinner.WithSpinner(spinner.MiniDot))
	m.setTheme(true)
	m.stack = []screen{newBrowse(m)}
	return m
}

// Run starts the prototype in the terminal.
func Run(s *cloud.Session, opts Options) error {
	_, err := tea.NewProgram(New(s, opts)).Run()
	return err
}

func (m *Model) setTheme(dark bool) {
	m.th = newTheme(dark)
	m.spin.Style = m.th.fg(m.th.accent)
	hs := help.DefaultStyles(dark)
	hs.ShortKey, hs.FullKey = m.th.fg(m.th.accent), m.th.fg(m.th.accent)
	hs.ShortDesc, hs.FullDesc = m.th.fg(m.th.muted), m.th.fg(m.th.muted)
	hs.ShortSeparator, hs.FullSeparator = m.th.fg(m.th.faint), m.th.fg(m.th.faint)
	m.help.Styles = hs
}

func (m *Model) top() screen { return m.stack[len(m.stack)-1] }

func (m *Model) busy() bool {
	for _, s := range m.stack {
		if s.busy() {
			return true
		}
	}
	return false
}

func (m *Model) Init() tea.Cmd {
	return tea.Batch(tea.RequestBackgroundColor, m.stack[0].init(m))
}

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		m.help.SetWidth(msg.Width - 2)
	case tea.BackgroundColorMsg:
		m.setTheme(msg.IsDark())
	case spinner.TickMsg:
		if !m.busy() {
			m.spinning = false
			return m, nil
		}
		m.spin, cmd = m.spin.Update(msg)
		return m, cmd
	case toastExpired:
		if m.toast != nil && m.toast.seq == msg.seq {
			m.toast = nil
		}
		return m, nil
	case projectSwitchedMsg:
		if msg.err != nil {
			return m, m.failed("Switching project failed", msg.err)
		}
		// A new scope: start over with fresh lists.
		m.sess = msg.sess
		m.stack = []screen{newBrowse(m)}
		return m, tea.Batch(m.stack[0].init(m), m.notify(toastOK, "Now in project "+msg.sess.ProjectName), m.spinCmd())
	case pushMsg:
		m.stack = append(m.stack, msg.s)
		cmd = msg.s.init(m)
	case popMsg:
		if len(m.stack) > 1 {
			m.stack = m.stack[:len(m.stack)-1]
		}
	case choicesReadyMsg:
		if msg.err != nil {
			return m, m.failed(msg.act.Name, msg.err)
		}
		return m, m.choiceMenu(msg.rs, msg.act, msg.choices)
	case formReadyMsg:
		if msg.err != nil {
			return m, m.failed(msg.act.Name, msg.err)
		}
		return m, m.actionForm(msg.rs, msg.act, msg.form)
	case plansMsg:
		return m, m.showPlans(msg.plans)
	case actionDoneMsg:
		level, text := toastOK, msg.text+": done"
		if len(msg.failed) > 0 {
			level, text = toastErr, fmt.Sprintf("%s: %d failed – %s", msg.text, len(msg.failed), strings.Join(msg.failed, "; "))
		}
		m.sess.Forget()
		var cmds []tea.Cmd
		for _, s := range m.stack {
			cmds = append(cmds, s.update(m, msg))
		}
		return m, tea.Batch(append(cmds, m.report(level, text, strings.Join(msg.details, "\n\n")), m.spinCmd())...)
	case tea.KeyPressMsg:
		if msg.String() == "ctrl+c" {
			return m, tea.Quit
		}
		if m.modal != nil {
			return m, tea.Batch(m.modal.update(m, msg), m.spinCmd())
		}
		switch {
		case !m.typing && m.toast != nil && m.toast.level == toastErr && key.Matches(msg, keyDismiss):
			m.toast = nil
			return m, nil
		case !m.typing && key.Matches(msg, keyMessages):
			if _, open := m.top().(*messagesScreen); !open {
				m.toast = nil
				return m, push(&messagesScreen{})
			}
			return m, nil
		case !m.typing && key.Matches(msg, keys.Quit):
			return m, tea.Quit
		case !m.typing && key.Matches(msg, keys.Help):
			m.fullHelp = !m.fullHelp
			return m, nil
		}
		cmd = m.top().update(m, msg)
	default:
		var cmds []tea.Cmd
		if m.modal != nil { // forms need their internal messages
			cmds = append(cmds, m.modal.update(m, msg))
		}
		for _, s := range m.stack {
			cmds = append(cmds, s.update(m, msg))
		}
		cmd = tea.Batch(cmds...)
	}
	return m, tea.Batch(cmd, m.spinCmd())
}

// spinCmd starts the spinner when something is loading.
func (m *Model) spinCmd() tea.Cmd {
	if !m.busy() || m.spinning {
		return nil
	}
	m.spinning = true
	return m.spin.Tick
}

type projectSwitchedMsg struct {
	sess *cloud.Session
	err  error
}

// switchProject re-authenticates scoped to another project.
func (m *Model) switchProject(p resource.Resource) tea.Cmd {
	if p.ID == m.sess.ProjectID {
		return m.notify(toastInfo, "Already in project "+p.Display())
	}
	if !m.sess.CanSwitchProject() {
		return m.notify(toastErr, "These credentials are bound to one project")
	}
	old := m.sess
	return tea.Batch(m.notify(toastInfo, "Switching to project "+p.Display()+"…"), func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		ns, err := old.WithProject(ctx, p.ID)
		if ns != nil && ns.ProjectName == "" {
			ns.ProjectName = p.Name // the domain-scoped fallback token names no project
		}
		return projectSwitchedMsg{ns, err}
	})
}

func (m *Model) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	v.WindowTitle = "o9s"
	return v
}

func (m *Model) render() string {
	if m.w == 0 || m.h == 0 {
		return ""
	}
	header := m.header()
	var helpView string
	ks := m.top().keys()
	if m.modal != nil {
		ks = m.modal.keys()
	}
	if m.toast != nil && m.toast.level == toastErr && m.modal == nil {
		ks = append([]key.Binding{keyDismiss, keyMessages}, ks...)
	}
	if m.fullHelp {
		helpView = m.help.FullHelpView(chunk(ks, 4))
	} else {
		// The first keys (the ones for the hovered resource come first), as
		// many as fit, and always ? for the rest.
		var short []key.Binding
		seen := map[string]bool{keys.Help.Help().Key: true}
		for _, k := range ks {
			if h := k.Help().Key; !seen[h] && len(short) < 9 {
				seen[h] = true
				short = append(short, k)
			}
		}
		helpView = m.help.ShortHelpView(append(short, keys.Help))
		for len(short) > 1 && strings.Contains(ansi.Strip(helpView), "…") { // too wide: drop keys, keep ?
			short = short[:len(short)-1]
			helpView = m.help.ShortHelpView(append(short, keys.Help))
		}
	}
	helpLines := strings.Split(lipgloss.NewStyle().PaddingLeft(1).Render(helpView), "\n")
	bodyH := m.h - 2 - len(helpLines)
	body := fill(m.top().view(m, m.w, bodyH), bodyH)
	if m.modal != nil { // centred over the body
		box := m.modal.view(m, m.w-4, bodyH)
		x := max(0, (m.w-ansi.StringWidth(box[0]))/2)
		top := max(0, (bodyH-len(box))/3)
		for i, l := range box {
			if top+i < len(body) {
				body[top+i] = overlayAt(padRight(body[top+i], m.w), l, x)
			}
		}
	}
	lines := append(append([]string{header, ""}, body...), helpLines...)
	if m.toast != nil { // top-right corner, over the header
		box := m.toastBox()
		at := 0
		for i, l := range box {
			if at+i >= 0 && at+i < len(lines) {
				lines[at+i] = overlayRight(lines[at+i], l, m.w)
			}
		}
	}
	return strings.Join(lines, "\n")
}

func (m *Model) toastBox() []string {
	th := m.th
	icon, c := "•", th.accent
	switch m.toast.level {
	case toastOK:
		icon, c = "✓", th.ok
	case toastWarn:
		icon, c = "!", th.warn
	case toastErr:
		icon, c = "✕", th.bad
	}
	// Wrapped, not cut: errors are worth reading. Very long ones end with a
	// pointer to the message log.
	width := max(20, min(90, m.w*3/5))
	lines := strings.Split(lipgloss.NewStyle().Width(width).Render(m.toast.text), "\n")
	if len(lines) > 6 {
		lines = append(lines[:5], ansi.Truncate(lines[5], width-24, "…")+th.fg(th.muted).Render(" ! shows all of it"))
	}
	body := th.fg(c).Bold(true).Render(icon) + " " + th.fg(th.text).Render(strings.Join(lines, "\n  "))
	if m.toast.level == toastErr {
		body += "\n" + th.fg(th.muted).Render("  x dismiss · ! details")
	}
	st := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(c).Padding(0, 1)
	return strings.Split(st.Render(body), "\n")
}

// overlayRight draws over onto the right end of base.
func overlayRight(base, over string, w int) string {
	ow := ansi.StringWidth(over)
	left := ansi.Truncate(base, max(0, w-ow-1), "")
	pad := max(0, w-ow-1-ansi.StringWidth(left))
	return left + "\x1b[0m" + strings.Repeat(" ", pad) + over + " "
}

func chunk(bs []key.Binding, n int) [][]key.Binding {
	var out [][]key.Binding
	for len(bs) > 0 {
		k := min(n, len(bs))
		out = append(out, bs[:k])
		bs = bs[k:]
	}
	return out
}

func (m *Model) header() string {
	var pill strings.Builder // the wordmark: a small gradient pill
	for i, bg := range lipgloss.Blend1D(5, m.th.accent, m.th.accent2) {
		pill.WriteString(lipgloss.NewStyle().Bold(true).Foreground(m.th.onAccent).Background(bg).Render(string(" o9s "[i])))
	}
	ctx := m.sess.CloudName
	if m.sess.Region != "" {
		ctx += " · " + m.sess.Region
	}
	ctx += " · " + m.sess.ProjectName
	if m.sess.DomainScoped() {
		ctx += " (no role)" // switched with a domain token; some lists may be policy-restricted
	}
	left := " " + pill.String() + "  " + m.th.fg(m.th.muted).Render(ctx)
	var crumbs []string
	for i, s := range m.stack {
		if len(m.stack) == 1 {
			break // the tab bar already says where we are
		}
		st := m.th.fg(m.th.faint)
		if i == len(m.stack)-1 {
			st = m.th.fg(m.th.text)
		}
		crumbs = append(crumbs, st.Render(s.crumb()))
	}
	right := strings.Join(crumbs, m.th.fg(m.th.faint).Render(" › ")) + " "
	if m.opts.ReadOnly {
		right = lipgloss.NewStyle().Foreground(m.th.warn).Bold(true).Render("read-only") + "  " + right
	}
	gap := m.w - ansi.StringWidth(left) - ansi.StringWidth(right)
	if gap < 1 {
		return ansi.Truncate(left, m.w, "…")
	}
	return left + strings.Repeat(" ", gap) + right
}

// keys used across screens.
var keys = struct {
	Move, Up, Down, PgUp, PgDown, Top, Bottom    key.Binding
	Deeper, Relations, Sidebar, Close, Follow    key.Binding
	Tree, Describe                               key.Binding
	Filter, GoTo, Refresh, Back, Help, Quit      key.Binding
	Toggle, Expand, Collapse, Reroot, ClearInput key.Binding
	Select, Copy, Project                        key.Binding
	Actions, Delete, Mark, MarkAll, Health, Logs key.Binding
	History                                      key.Binding
}{
	Actions:    key.NewBinding(key.WithKeys("a"), key.WithHelp("a", "actions")),
	Delete:     key.NewBinding(key.WithKeys("ctrl+d"), key.WithHelp("ctrl+d", "delete")),
	Mark:       key.NewBinding(key.WithKeys("space", " "), key.WithHelp("space", "mark")),
	MarkAll:    key.NewBinding(key.WithKeys("ctrl+a"), key.WithHelp("ctrl+a", "mark all")),
	Health:     key.NewBinding(key.WithKeys("s"), key.WithHelp("s", "LB health")),
	Logs:       key.NewBinding(key.WithKeys("L"), key.WithHelp("L", "console log")),
	History:    key.NewBinding(key.WithKeys("H"), key.WithHelp("H", "history")),
	Project:    key.NewBinding(key.WithKeys("p"), key.WithHelp("p", "project")),
	Move:       key.NewBinding(key.WithKeys("up", "down"), key.WithHelp("↑↓", "move")), // help only
	Up:         key.NewBinding(key.WithKeys("up", "k"), key.WithHelp("↑/k", "up")),
	Down:       key.NewBinding(key.WithKeys("down", "j"), key.WithHelp("↓/j", "down")),
	PgUp:       key.NewBinding(key.WithKeys("pgup", "ctrl+b"), key.WithHelp("pgup", "page up")),
	PgDown:     key.NewBinding(key.WithKeys("pgdown", "ctrl+f"), key.WithHelp("pgdn", "page down")),
	Top:        key.NewBinding(key.WithKeys("home", "g"), key.WithHelp("g", "top")),
	Bottom:     key.NewBinding(key.WithKeys("end", "G"), key.WithHelp("G", "bottom")),
	Deeper:     key.NewBinding(key.WithKeys("right", "l", "enter"), key.WithHelp("→", "open")),
	Relations:  key.NewBinding(key.WithKeys("right", "l", "enter"), key.WithHelp("→", "relations")),
	Sidebar:    key.NewBinding(key.WithKeys("left", "h"), key.WithHelp("←", "sidebar")),
	Close:      key.NewBinding(key.WithKeys("left", "h"), key.WithHelp("←", "close")),
	Follow:     key.NewBinding(key.WithKeys("right", "l", "enter"), key.WithHelp("→", "go to")),
	Tree:       key.NewBinding(key.WithKeys("t"), key.WithHelp("t", "tree")),
	Describe:   key.NewBinding(key.WithKeys("d"), key.WithHelp("d", "describe")),
	Filter:     key.NewBinding(key.WithKeys("/"), key.WithHelp("/", "filter")),
	GoTo:       key.NewBinding(key.WithKeys(":", "ctrl+k"), key.WithHelp(":", "go to / find")),
	Refresh:    key.NewBinding(key.WithKeys("r"), key.WithHelp("r", "refresh")),
	Back:       key.NewBinding(key.WithKeys("esc", "backspace"), key.WithHelp("esc", "back")),
	Help:       key.NewBinding(key.WithKeys("?"), key.WithHelp("?", "more")),
	Quit:       key.NewBinding(key.WithKeys("q"), key.WithHelp("q", "quit")),
	Toggle:     key.NewBinding(key.WithKeys("enter", "space", " "), key.WithHelp("enter", "expand")),
	Expand:     key.NewBinding(key.WithKeys("right", "l"), key.WithHelp("→", "expand")),
	Collapse:   key.NewBinding(key.WithKeys("left", "h"), key.WithHelp("←", "collapse")),
	Reroot:     key.NewBinding(key.WithKeys("o"), key.WithHelp("o", "open as tree")),
	ClearInput: key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "cancel")),
	Select:     key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "select")),
	Copy:       key.NewBinding(key.WithKeys("c"), key.WithHelp("c", "copy…")),
}
