// Package ui is the k9s-style terminal interface of o9s.
package ui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/atotto/clipboard"
	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/Wieneo/o9s/internal/cloud"
	"github.com/Wieneo/o9s/internal/resource"
)

// Options configure the UI.
type Options struct {
	ReadOnly bool
	Refresh  time.Duration
	Start    string // initial command, e.g. "servers" or "lb web"
	Version  string
	// Connect opens a session for a cloud name (used by :clouds).
	Connect func(ctx context.Context, cloudName string) (*cloud.Session, error)
	// Clipboard overrides the system clipboard (tests).
	Clipboard func(string) error
}

// view is one screen on the navigation stack.
type view interface {
	tview.Primitive
	crumb() string
	hints() []hint
	start()
	stop()
}

// filterable views support "/" filtering.
type filterable interface {
	filter() string
	setFilter(string)
}

// markable views support multi-select; esc clears marks first.
type markable interface {
	hasMarks() bool
	clearMarks()
}

type hint struct{ key, desc string }

type promptMode int

const (
	promptNone promptMode = iota
	promptCommand
	promptFilter
)

// App is the o9s terminal application.
type App struct {
	*tview.Application
	opts    Options
	session *cloud.Session

	root      *tview.Pages // main layout plus modal overlays
	layout    *tview.Flex
	header    tview.Primitive
	info      *tview.TextView
	hintsView *tview.TextView
	prompt    *tview.InputField
	mode      promptMode
	content   *tview.Pages
	crumbs    *tview.TextView
	flashView *tview.TextView
	flashSeq  int

	wide     bool // show full IDs in tables (ctrl-w)
	stack    []view
	pageSeq  int
	pageOf   map[view]string
	homeKind resource.Kind
}

// New builds the application for an authenticated session.
func New(s *cloud.Session, opts Options) *App {
	if opts.Refresh <= 0 {
		opts.Refresh = 15 * time.Second
	}
	if opts.Start == "" {
		opts.Start = "servers"
	}
	if opts.Clipboard == nil {
		opts.Clipboard = clipboard.WriteAll
	}
	a := &App{
		Application: tview.NewApplication(),
		opts:        opts,
		session:     s,
		pageOf:      map[view]string{},
		homeKind:    resource.KindServer,
	}
	a.build()
	a.EnableMouse(true)
	a.SetInputCapture(a.globalKeys)
	a.command(opts.Start)
	return a
}

func (a *App) build() {
	a.info = tview.NewTextView().SetDynamicColors(true).SetWrap(false)
	a.hintsView = tview.NewTextView().SetDynamicColors(true).SetWrap(false)
	logo := tview.NewTextView().SetDynamicColors(true).SetTextAlign(tview.AlignRight).
		SetText("[orange::b]       ___      \n  ___ / _ \\ ___ \n / _ \\\\_, /(_-< \n \\___/ /_/ /__/ \n[gray::-]" + a.opts.Version + " ")
	header := tview.NewFlex().
		AddItem(a.info, 0, 3, false).
		AddItem(a.hintsView, 0, 5, false).
		AddItem(logo, 17, 0, false)

	a.prompt = tview.NewInputField().
		SetFieldBackgroundColor(tcell.ColorDefault).
		SetFieldTextColor(tcell.ColorWhite)
	a.prompt.SetBorder(true).SetBorderColor(tcell.ColorSeaGreen)
	a.prompt.SetAutocompleteFunc(a.autocomplete)
	a.prompt.SetAutocompletedFunc(func(text string, _ int, source int) bool {
		if source == tview.AutocompletedNavigate {
			return false
		}
		a.prompt.SetText(text)
		if source == tview.AutocompletedEnter {
			a.closePrompt()
			a.command(text)
		}
		return true
	})
	a.prompt.SetChangedFunc(func(text string) {
		if a.mode == promptFilter {
			if f, ok := a.top().(filterable); ok {
				f.setFilter(text)
			}
		}
	})
	a.prompt.SetDoneFunc(func(key tcell.Key) {
		text, mode := a.prompt.GetText(), a.mode
		a.closePrompt()
		switch {
		case key == tcell.KeyEscape && mode == promptFilter:
			if f, ok := a.top().(filterable); ok {
				f.setFilter("")
			}
		case key == tcell.KeyEnter && mode == promptCommand:
			a.command(text)
		}
	})

	a.content = tview.NewPages()
	a.crumbs = tview.NewTextView().SetDynamicColors(true)
	a.flashView = tview.NewTextView().SetDynamicColors(true)

	a.layout = tview.NewFlex().SetDirection(tview.FlexRow)
	a.root = tview.NewPages().AddPage("main", a.layout, true, true)
	a.header = header
	a.relayout()
	a.SetRoot(a.root, true)
}

func (a *App) relayout() {
	a.layout.Clear()
	a.layout.AddItem(a.header, 5, 0, false)
	if a.mode != promptNone {
		a.layout.AddItem(a.prompt, 3, 0, true)
	}
	a.layout.AddItem(a.content, 0, 1, true)
	a.layout.AddItem(a.crumbs, 1, 0, false)
	a.layout.AddItem(a.flashView, 1, 0, false)
}

// --- navigation -----------------------------------------------------------------

func (a *App) top() view {
	if len(a.stack) == 0 {
		return nil
	}
	return a.stack[len(a.stack)-1]
}

func (a *App) push(v view) {
	if t := a.top(); t != nil {
		t.stop()
	}
	a.pageSeq++
	name := fmt.Sprintf("view-%d", a.pageSeq)
	a.pageOf[v] = name
	a.stack = append(a.stack, v)
	a.content.AddAndSwitchToPage(name, v, true)
	a.SetFocus(v)
	v.start()
	a.updateChrome()
}

func (a *App) pop() {
	if len(a.stack) <= 1 {
		return
	}
	t := a.top()
	t.stop()
	a.content.RemovePage(a.pageOf[t])
	delete(a.pageOf, t)
	a.stack = a.stack[:len(a.stack)-1]
	n := a.top()
	a.content.SwitchToPage(a.pageOf[n])
	a.SetFocus(n)
	n.start()
	a.updateChrome()
}

// reset replaces the whole stack, like switching resources with ":" in k9s.
func (a *App) reset(v view) {
	// Add the new page before removing the old ones: removing every page
	// first leaves tview's Pages holding focus itself, which then swallows
	// keys meant for modals.
	old := a.stack
	for _, o := range old {
		o.stop()
	}
	a.stack = nil
	a.push(v)
	for _, o := range old {
		a.content.RemovePage(a.pageOf[o])
		delete(a.pageOf, o)
	}
}

// --- chrome ---------------------------------------------------------------------

func (a *App) updateChrome() {
	s := a.session
	scope := "project"
	if s.AllProjects() {
		scope = "[fuchsia::b]all projects[-::-]"
	}
	mode := "read-write"
	if a.opts.ReadOnly {
		mode = "[red::b]read-only[-::-]"
	}
	if s.IsAdmin() {
		scope += " [gray](admin)[white]"
	}
	label := func(k string) string { return fmt.Sprintf("[%s]%-9s[white]", colorInfoLabel, k) }
	region := ""
	if s.Region != "" {
		region = " [gray](" + tview.Escape(s.Region) + ")[white]"
	}
	a.info.SetText(strings.Join([]string{
		label("Cloud:") + tview.Escape(s.CloudName) + region,
		label("Project:") + tview.Escape(s.ProjectName),
		label("User:") + tview.Escape(s.UserName),
		label("Scope:") + scope,
		label("Mode:") + mode,
	}, "\n"))

	var hs []hint
	if t := a.top(); t != nil {
		hs = append(hs, t.hints()...)
	}
	hs = append(hs, hint{":", "command"}, hint{"?", "help"})
	if len(a.stack) > 1 {
		hs = append(hs, hint{"esc", "back"})
	}
	a.hintsView.SetText(formatHints(hs, 5))

	var crumbs []string
	for i, v := range a.stack {
		bg := "aqua"
		if i == len(a.stack)-1 {
			bg = "orange"
		}
		crumbs = append(crumbs, fmt.Sprintf("[black:%s:b] %s [-:-:-]", bg, tview.Escape(v.crumb())))
	}
	a.crumbs.SetText(strings.Join(crumbs, " "))
}

func formatHints(hs []hint, rows int) string {
	cols := (len(hs) + rows - 1) / rows
	width := make([]int, cols)
	for i, h := range hs {
		width[i/rows] = max(width[i/rows], len(h.key)+len(h.desc)+3)
	}
	lines := make([]string, rows)
	for i, h := range hs {
		col, row := i/rows, i%rows
		pad := width[col] - len(h.key) - len(h.desc) - 2
		lines[row] += fmt.Sprintf("[%s]<%s>[white] %s%s", colorKey, h.key, h.desc, strings.Repeat(" ", pad+1))
	}
	return strings.Join(lines, "\n")
}

type flashLevel int

const (
	flashInfo flashLevel = iota
	flashOK
	flashWarn
	flashErr
)

// flash shows a transient status message in the footer. Must run on the UI goroutine.
func (a *App) flash(level flashLevel, format string, args ...any) {
	color := map[flashLevel]string{flashInfo: "aqua", flashOK: "lime", flashWarn: "orange", flashErr: "orangered"}[level]
	a.flashSeq++
	seq := a.flashSeq
	a.flashView.SetText(fmt.Sprintf("[%s]%s", color, tview.Escape(fmt.Sprintf(format, args...))))
	go func() {
		time.Sleep(8 * time.Second)
		a.QueueUpdateDraw(func() {
			if a.flashSeq == seq {
				a.flashView.SetText("")
			}
		})
	}()
}

// --- keys & prompt --------------------------------------------------------------

func (a *App) modalOpen() bool {
	name, _ := a.root.GetFrontPage()
	return name != "main"
}

func (a *App) globalKeys(ev *tcell.EventKey) *tcell.EventKey {
	if ev.Key() == tcell.KeyCtrlC {
		a.Stop()
		return nil
	}
	if a.modalOpen() || a.mode != promptNone {
		return ev
	}
	switch ev.Key() {
	case tcell.KeyEscape:
		if m, ok := a.top().(markable); ok && m.hasMarks() {
			m.clearMarks()
			return nil
		}
		if f, ok := a.top().(filterable); ok && f.filter() != "" {
			f.setFilter("")
			return nil
		}
		a.pop()
		return nil
	case tcell.KeyRune:
		switch ev.Rune() {
		case ':':
			a.openPrompt(promptCommand, "")
			return nil
		case '/':
			if f, ok := a.top().(filterable); ok {
				a.openPrompt(promptFilter, f.filter())
			}
			return nil
		case '?':
			a.showHelp()
			return nil
		case '0':
			a.toggleAllProjects()
			return nil
		}
	}
	return ev
}

func (a *App) openPrompt(mode promptMode, text string) {
	a.mode = mode
	if mode == promptCommand {
		a.prompt.SetLabel("[aqua::b]> [-::-]")
		a.prompt.SetBorderColor(tcell.ColorDodgerBlue)
	} else {
		a.prompt.SetLabel("[seagreen::b]/ [-::-]")
		a.prompt.SetBorderColor(tcell.ColorSeaGreen)
	}
	a.prompt.SetText(text)
	a.relayout()
	a.SetFocus(a.prompt)
}

func (a *App) closePrompt() {
	a.mode = promptNone
	a.relayout()
	if t := a.top(); t != nil {
		a.SetFocus(t)
	}
}

func commandNames() []string {
	names := []string{"quit", "help", "all", "find", "orphans"}
	for _, sp := range resource.All() {
		if sp.List == nil {
			continue
		}
		names = append(names, sp.Plural, string(sp.Kind))
		names = append(names, sp.Aliases...)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func (a *App) autocomplete(text string) []string {
	text = strings.ToLower(strings.TrimSpace(text))
	if a.mode != promptCommand || text == "" || strings.Contains(text, " ") {
		return nil
	}
	var out []string
	for _, n := range commandNames() {
		if strings.HasPrefix(n, text) && n != text {
			out = append(out, n)
		}
	}
	return out
}

// command executes a ":" command such as "lb", "servers web" or "quit".
func (a *App) command(text string) {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return
	}
	switch strings.ToLower(fields[0]) {
	case "q", "q!", "quit", "exit":
		a.Stop()
		return
	case "help", "h":
		a.showHelp()
		return
	case "all":
		a.toggleAllProjects()
		return
	case "find", "f", "search", "grep":
		q := strings.TrimSpace(strings.TrimPrefix(text, fields[0]))
		if q == "" {
			a.flash(flashWarn, "usage: :find <ip | id | mac | text>")
			return
		}
		a.find(q)
		return
	case "orphans", "orphan", "leftovers", "cleanup":
		a.reset(newResultView(a, "orphans", "REASON", resource.Orphans))
		return
	}
	if len(fields) == 1 && resource.LooksLikeID(fields[0]) {
		a.find(fields[0])
		return
	}
	sp := resource.Lookup(fields[0])
	if sp != nil && sp.List == nil {
		a.flash(flashWarn, "%s can't be listed on their own – open a parent's relations (e.g. a pool's members)", sp.Plural)
		return
	}
	if sp == nil {
		a.flash(flashErr, "unknown resource %q – press ? for the list", fields[0])
		return
	}
	if sp.Kind != resource.KindProject && sp.Kind != resource.KindCloud {
		a.homeKind = sp.Kind
	}
	t := newTableView(a, sp, sp.Plural, sp.List)
	t.isRoot = true
	if len(fields) > 1 {
		t.filterText = strings.Join(fields[1:], " ")
	}
	a.reset(t)
}

func (a *App) toggleAllProjects() {
	a.session.SetAllProjects(!a.session.AllProjects())
	if a.session.AllProjects() {
		msg := "showing all projects"
		if !a.session.IsAdmin() {
			msg += " (needs admin – some services may refuse)"
		}
		a.flash(flashInfo, "%s", msg)
	} else {
		a.flash(flashInfo, "showing project %s", a.session.ProjectName)
	}
	a.updateChrome()
	if t, ok := a.top().(*tableView); ok {
		t.load(true)
	}
}

// --- shared operations ------------------------------------------------------------

func (a *App) copy(text string) {
	if err := a.opts.Clipboard(text); err != nil {
		a.flash(flashErr, "copy failed: %v", err)
		return
	}
	if n := strings.Count(text, "\n"); n > 0 && !strings.Contains(text, ":") {
		a.flash(flashOK, "copied %d IDs", n+1)
		return
	}
	if len(text) > 80 {
		a.flash(flashOK, "copied %d characters", len(text))
		return
	}
	a.flash(flashOK, "copied %s", text)
}

// find answers "what is this?" for an IP, ID, MAC or text.
func (a *App) find(q string) {
	a.reset(newResultView(a, "find "+q, "MATCH", func(ctx context.Context, s *cloud.Session) ([]resource.Resource, error) {
		return resource.Find(ctx, s, q)
	}))
}

func (a *App) lbStatus(r resource.Resource) {
	if r.Kind != resource.KindLoadBalancer || r.Missing {
		a.flash(flashWarn, "s shows the health of load balancers – select one")
		return
	}
	a.push(newStatusView(a, r))
}

// openResource is what Enter does on a resource row.
func (a *App) openResource(r resource.Resource) {
	switch r.Kind {
	case resource.KindProject:
		a.switchProject(r)
	case resource.KindCloud:
		a.switchCloud(r.ID)
	default:
		a.push(newTreeView(a, r))
	}
}

func (a *App) describe(r resource.Resource) {
	a.push(newDescribeView(a, r))
}

func (a *App) logs(r resource.Resource) {
	if sp := resource.SpecFor(r.Kind); sp == nil || sp.Logs == nil {
		a.flash(flashWarn, "no console log for %s", kindLabel(r.Kind))
		return
	}
	a.push(newLogView(a, r))
}

func (a *App) switchProject(p resource.Resource) {
	if p.ID == a.session.ProjectID {
		a.command(string(a.homeKind))
		return
	}
	if !a.session.CanSwitchProject() {
		a.flash(flashErr, "these credentials are bound to one project")
		return
	}
	a.flash(flashInfo, "switching to project %s…", p.Display())
	old := a.session
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		ns, err := old.WithProject(ctx, p.ID)
		a.QueueUpdateDraw(func() {
			if err != nil {
				a.flash(flashErr, "switching project: %s", resource.ShortError(err))
				return
			}
			a.session = ns
			a.command(string(a.homeKind))
			a.flash(flashOK, "now in project %s", ns.ProjectName)
		})
	}()
}

func (a *App) switchCloud(name string) {
	if a.opts.Connect == nil {
		a.flash(flashErr, "switching clouds is not available")
		return
	}
	a.flash(flashInfo, "connecting to %s…", name)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		ns, err := a.opts.Connect(ctx, name)
		a.QueueUpdateDraw(func() {
			if err != nil {
				a.flash(flashErr, "connecting to %s: %s", name, resource.ShortError(err))
				return
			}
			a.session = ns
			a.command(string(a.homeKind))
			a.flash(flashOK, "connected to %s", name)
		})
	}()
}

// kindHints are the keys that only apply to some kinds of resources.
func kindHints(k resource.Kind) []hint {
	switch k {
	case resource.KindServer:
		return []hint{{"l", "console log"}}
	case resource.KindLoadBalancer:
		return []hint{{"s", "LB health"}}
	}
	return nil
}
