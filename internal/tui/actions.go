package tui

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/Wieneo/o9s/internal/cloud"
	"github.com/Wieneo/o9s/internal/resource"
)

// modal is an overlay that takes the keyboard while it is open: the
// actions menu, confirmations, delete plans and forms.
type modal interface {
	update(m *Model, msg tea.Msg) tea.Cmd
	view(m *Model, w, h int) []string
	keys() []key.Binding
}

func (m *Model) open(md modal) tea.Cmd {
	m.modal = md
	if f, ok := md.(*formModal); ok {
		return f.form.Init()
	}
	return nil
}

func (m *Model) closeModal() { m.modal = nil }

// describeTargets renders "fip 203.0.113.50" or "3 resources (2 fip, 1 volume)".
func describeTargets(rs []resource.Resource) string {
	if len(rs) == 1 {
		return kindLabel(rs[0].Kind) + " " + label(rs[0])
	}
	counts := map[string]int{}
	var kinds []string
	for _, r := range rs {
		k := kindLabel(r.Kind)
		if counts[k] == 0 {
			kinds = append(kinds, k)
		}
		counts[k]++
	}
	var parts []string
	for _, k := range kinds {
		parts = append(parts, fmt.Sprintf("%d %s", counts[k], k))
	}
	return fmt.Sprintf("%d resources (%s)", len(rs), strings.Join(parts, ", "))
}

// commonActions are the actions available on every one of rs.
func commonActions(rs []resource.Resource) []resource.Action {
	if len(rs) == 0 || resource.SpecFor(rs[0].Kind) == nil {
		return nil
	}
	var out []resource.Action
	for _, act := range resource.SpecFor(rs[0].Kind).ActionsFor(rs[0]) {
		if act.Single && len(rs) > 1 {
			continue
		}
		if !slices.ContainsFunc(rs, func(r resource.Resource) bool {
			sp := resource.SpecFor(r.Kind)
			if sp == nil || r.Missing {
				return true
			}
			_, ok := sp.Action(act.ID, r)
			return !ok
		}) {
			out = append(out, act)
		}
	}
	return out
}

// --- menu ------------------------------------------------------------------------------------

type menuItem struct {
	label  string
	note   string // muted, after the label
	key    rune
	danger bool
	run    func() tea.Cmd
}

type menuModal struct {
	title string
	intro []line // context above the items
	items []menuItem
	idx   int
}

func (d *menuModal) keys() []key.Binding {
	return []key.Binding{keys.Move, keys.Select, keys.ClearInput}
}

func (d *menuModal) update(m *Model, msg tea.Msg) tea.Cmd {
	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return nil
	}
	choose := func(i int) tea.Cmd {
		m.closeModal()
		return d.items[i].run()
	}
	switch km.String() {
	case "esc", "q":
		m.closeModal()
	case "up", "k":
		d.idx = max(0, d.idx-1)
	case "down", "j":
		d.idx = min(len(d.items)-1, d.idx+1)
	case "enter":
		return choose(d.idx)
	default:
		for i, it := range d.items {
			if km.Text == string(it.key) {
				return choose(i)
			}
		}
	}
	return nil
}

func (d *menuModal) view(m *Model, w, h int) []string {
	th := m.th
	body := slices.Clone(d.intro)
	if len(body) > 0 {
		body = append(body, nil)
	}
	for i, it := range d.items {
		var l line
		lead, st := seg{"  ", lipgloss.NewStyle()}, th.fg(th.text)
		if it.danger {
			st = th.fg(th.bad)
		}
		if i == d.idx {
			lead, st = seg{"▌ ", th.fg(th.accent)}, st.Bold(true)
		}
		l.addSeg(lead)
		l.add(string(it.key)+"  ", th.fg(th.accent))
		l.add(it.label, st)
		if it.note != "" {
			l.add("  "+it.note, th.fg(th.muted))
		}
		body = append(body, l)
	}
	width := ansi.StringWidth(d.title) + 8
	for _, it := range d.items {
		width = max(width, ansi.StringWidth(it.label)+ansi.StringWidth(it.note)+14)
	}
	for _, l := range d.intro {
		width = max(width, lineWidth(l)+6)
	}
	return th.box(d.title, body, min(width, w), len(body)+2, true)
}

// --- dialog ----------------------------------------------------------------------------------

// dialogModal shows text and buttons; the first button (Cancel) is
// focused, so a stray enter never confirms anything dangerous.
type dialogModal struct {
	title   string
	body    []line
	buttons []string
	idx     int    // the focused button: Cancel for dangerous dialogs, OK otherwise
	yes     string // the button y presses ("" for none); n and esc cancel
	danger  bool
	scroll  int
	choose  func(label string) tea.Cmd
}

func (d *dialogModal) keys() []key.Binding {
	var ks []key.Binding
	if d.yes != "" {
		ks = append(ks, key.NewBinding(key.WithKeys("y"), key.WithHelp("y", strings.ToLower(d.yes))))
	}
	return append(ks,
		key.NewBinding(key.WithKeys("n"), key.WithHelp("n", "cancel")),
		key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", strings.ToLower(d.buttons[d.idx]))),
		key.NewBinding(key.WithKeys("tab"), key.WithHelp("tab/←→", "button")),
		key.NewBinding(key.WithKeys("up"), key.WithHelp("↑↓", "scroll")),
	)
}

func (d *dialogModal) update(m *Model, msg tea.Msg) tea.Cmd {
	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return nil
	}
	switch km.String() {
	case "esc", "q", "n":
		m.closeModal()
		return d.choose("")
	case "y":
		if d.yes != "" {
			m.closeModal()
			return d.choose(d.yes)
		}
	case "tab", "right", "l":
		d.idx = (d.idx + 1) % len(d.buttons)
	case "shift+tab", "left", "h":
		d.idx = (d.idx + len(d.buttons) - 1) % len(d.buttons)
	case "up", "k":
		d.scroll = max(0, d.scroll-1)
	case "down", "j":
		d.scroll = min(max(0, len(d.body)-1), d.scroll+1)
	case "enter":
		m.closeModal()
		return d.choose(d.buttons[d.idx])
	}
	return nil
}

func (d *dialogModal) view(m *Model, w, h int) []string {
	th := m.th
	width := min(w, 100)
	room := max(3, h-6)
	body := d.body[min(d.scroll, max(0, len(d.body)-1)):]
	if len(body) > room {
		body = append(body[:room-1], line{{"… ↓ scroll for more", th.fg(th.muted)}})
	}
	var buttons line
	for i, b := range d.buttons {
		st := lipgloss.NewStyle().Padding(0, 1).Foreground(th.text).Background(th.selBG)
		if i == d.idx {
			bg := th.accent
			if d.danger && i > 0 {
				bg = th.bad
			}
			st = st.Bold(true).Foreground(th.onAccent).Background(bg)
		}
		buttons.addSeg(seg{" " + b + " ", st})
		buttons.add("  ", lipgloss.NewStyle())
	}
	pad := max(0, (width-4-lineWidth(buttons))/2)
	buttons = append(line{{strings.Repeat(" ", pad), lipgloss.NewStyle()}}, buttons...)
	lines := append(append(slices.Clone(body), nil), buttons)
	return th.box(d.title, lines, width, len(lines)+2, true)
}

// confirm asks before an action: y or enter confirms a harmless one; for a
// dangerous one Cancel is focused, so only y (or tab, enter) confirms.
func (m *Model) confirm(title string, body []line, okLabel string, danger bool, onYes func() tea.Cmd) tea.Cmd {
	idx := 1
	if danger {
		idx = 0
	}
	return m.open(&dialogModal{title: title, body: body, buttons: []string{"Cancel", okLabel}, idx: idx, yes: okLabel, danger: danger,
		choose: func(label string) tea.Cmd {
			if label == okLabel {
				return onYes()
			}
			return nil
		}})
}

// --- forms -----------------------------------------------------------------------------------

// formModal hosts a huh form for actions with parameters.
type formModal struct {
	title  string
	intro  string
	form   *huh.Form
	submit func() tea.Cmd
}

func (f *formModal) keys() []key.Binding {
	return []key.Binding{
		key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "next / apply")),
		key.NewBinding(key.WithKeys("shift+tab"), key.WithHelp("shift+tab", "previous")),
		keys.ClearInput,
	}
}

func (f *formModal) update(m *Model, msg tea.Msg) tea.Cmd {
	if km, ok := msg.(tea.KeyPressMsg); ok && km.String() == "esc" {
		m.closeModal()
		return nil
	}
	model, cmd := f.form.Update(msg)
	if form, ok := model.(*huh.Form); ok {
		f.form = form
	}
	switch f.form.State {
	case huh.StateCompleted:
		m.closeModal()
		return tea.Batch(cmd, f.submit())
	case huh.StateAborted:
		m.closeModal()
	}
	return cmd
}

func (f *formModal) view(m *Model, w, h int) []string {
	width := min(w, 80)
	f.form.WithWidth(width - 4)
	var body []string
	if f.intro != "" { // wrapped above the fields
		intro := lipgloss.NewStyle().Width(width - 4).Foreground(m.th.muted).Render(f.intro)
		body = append(strings.Split(intro, "\n"), "")
	}
	body = append(body, strings.Split(strings.TrimRight(f.form.View(), "\n"), "\n")...)
	return m.th.boxRendered(f.title, body, width, min(h, len(body)+2), true)
}

// actionForm builds a huh form from an action's fields.
func (m *Model) actionForm(rs []resource.Resource, act resource.Action, f resource.Form) tea.Cmd {
	strs := map[string]*string{}
	bools := map[string]*bool{}
	var fields []huh.Field
	for _, fld := range f.Fields {
		switch {
		case fld.Bool:
			v := fld.Value == "true"
			bools[fld.Key] = &v
			fields = append(fields, huh.NewConfirm().Title(fld.Label).Value(bools[fld.Key]))
		case len(fld.Options) > 0:
			v := fld.Value
			strs[fld.Key] = &v
			fields = append(fields, huh.NewSelect[string]().Title(fld.Label).Inline(len(f.Fields) > 1).
				Options(huh.NewOptions(fld.Options...)...).Value(strs[fld.Key]))
		default:
			v := fld.Value
			strs[fld.Key] = &v
			fields = append(fields, huh.NewInput().Title(fld.Label).Value(strs[fld.Key]))
		}
	}
	form := huh.NewForm(huh.NewGroup(fields...)).WithShowHelp(false).
		WithTheme(huh.ThemeFunc(huh.ThemeCharm))
	return m.open(&formModal{title: act.Name + ": " + describeTargets(rs), intro: f.Intro, form: form, submit: func() tea.Cmd {
		values := map[string]string{}
		for k, v := range strs {
			values[k] = *v
		}
		for k, v := range bools {
			values[k] = fmt.Sprint(*v)
		}
		return m.execute(rs, act.Verb, func(ctx context.Context, r resource.Resource) error {
			return act.RunWith(ctx, m.sess, r, values)
		})
	}})
}

// --- running actions --------------------------------------------------------------------------

type actionDoneMsg struct {
	text    string
	failed  []string // one line each
	details []string // the whole story each, for the message log
}

// execute runs fn for each resource in the background (a few at a time) and
// reports the outcome as a toast; the lists reload afterwards.
func (m *Model) execute(rs []resource.Resource, verb string, fn func(context.Context, resource.Resource) error) tea.Cmd {
	what := describeTargets(rs)
	return tea.Batch(m.notify(toastInfo, verb+" "+what+"…"), func() tea.Msg {
		var (
			mu      sync.Mutex
			failed  []string
			details []string
			wg      sync.WaitGroup
			sem     = make(chan struct{}, 4)
		)
		for _, r := range rs {
			wg.Go(func() {
				sem <- struct{}{}
				defer func() { <-sem }()
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
				defer cancel()
				if err := fn(ctx, r); err != nil {
					mu.Lock()
					failed = append(failed, label(r)+": "+resource.ShortError(err))
					details = append(details, label(r)+":\n"+resource.ErrorDetail(err))
					mu.Unlock()
				}
			})
		}
		wg.Wait()
		return actionDoneMsg{text: verb + " " + what, failed: failed, details: details}
	})
}

// actionMenu offers the actions available on rs.
func (m *Model) actionMenu(rs []resource.Resource) tea.Cmd {
	rs = slices.DeleteFunc(slices.Clone(rs), func(r resource.Resource) bool { return r.Missing })
	acts := commonActions(rs)
	if len(acts) == 0 {
		return m.notify(toastWarn, "No actions for "+describeTargets(rs))
	}
	var items []menuItem
	for _, act := range acts {
		name := act.Name
		if len(rs) > 1 {
			name += fmt.Sprintf(" (%d)", len(rs))
		}
		items = append(items, menuItem{label: name, key: act.Key, danger: act.Danger, run: func() tea.Cmd { return m.runAction(rs, act) }})
	}
	title := "actions · " + describeTargets(rs)
	if m.opts.ReadOnly {
		title += " · read-only"
	}
	return m.open(&menuModal{title: title, items: items})
}

// runAction asks for parameters or confirmation, then runs the action.
// Deletes go through the dependency-aware delete plan.
func (m *Model) runAction(rs []resource.Resource, act resource.Action) tea.Cmd {
	switch {
	case act.ID == "delete":
		return m.deleteFlow(rs)
	case m.opts.ReadOnly:
		return m.notify(toastWarn, "Read-only mode: "+strings.ToLower(act.Name)+" is disabled")
	case act.Choices != nil:
		sess := m.sess
		return func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			ch, err := act.Choices(ctx, sess, rs[0])
			return choicesReadyMsg{rs, act, ch, err}
		}
	case act.Form != nil:
		sess := m.sess
		return func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			f, err := act.Form(ctx, sess, rs[0])
			return formReadyMsg{rs, act, f, err}
		}
	}
	th := m.th
	body := []line{{{act.Name + " " + describeTargets(rs) + "?", th.fg(th.text).Bold(true)}}, nil}
	body = append(body, nameLines(m, rs, 12)...)
	return m.confirm("confirm", body, act.Name, act.Danger, func() tea.Cmd {
		return m.execute(rs, act.Verb, func(ctx context.Context, r resource.Resource) error {
			a, ok := resource.SpecFor(r.Kind).Action(act.ID, r)
			if !ok || a.Run == nil {
				return fmt.Errorf("%s no longer applies", strings.ToLower(act.Name))
			}
			return a.Run(ctx, m.sess, r)
		})
	})
}

type choicesReadyMsg struct {
	rs      []resource.Resource
	act     resource.Action
	choices resource.Choices
	err     error
}

// choiceMenu is the quick pick for an action with ready-made answers: what
// o9s found, then one key per answer – the suggested one first, so enter
// takes it. o opens the full form.
func (m *Model) choiceMenu(rs []resource.Resource, act resource.Action, ch resource.Choices) tea.Cmd {
	th := m.th
	var intro []line
	if len(rs) == 1 {
		for i, c := range ch.Context {
			st := th.fg(th.text)
			if i == len(ch.Context)-1 && len(ch.Context) > 1 {
				st = th.fg(th.muted)
			}
			intro = append(intro, line{{c, st}})
		}
	}
	var items []menuItem
	for _, c := range ch.Options {
		if c.Suggested && len(rs) > 1 {
			continue // the suggestion is for the first resource only
		}
		note := c.Note
		if c.Suggested {
			note = "suggested – " + note
		}
		items = append(items, menuItem{label: c.Label, note: note, key: c.Key, run: func() tea.Cmd {
			if len(c.Ask) > 0 { // one or two fields, then run
				return m.actionForm(rs, act, resource.Form{Fields: c.Ask})
			}
			return m.execute(rs, act.Verb, func(ctx context.Context, r resource.Resource) error {
				return act.RunWith(ctx, m.sess, r, c.Values)
			})
		}})
	}
	if act.Form != nil {
		items = append(items, menuItem{label: cmp.Or(ch.Other, "other…"), key: 'o', run: func() tea.Cmd {
			sess := m.sess
			return func() tea.Msg {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				f, err := act.Form(ctx, sess, rs[0])
				return formReadyMsg{rs, act, f, err}
			}
		}})
	}
	name := act.Name // "Set properties… (volume set)" → "Set properties"
	if i := strings.IndexAny(name, "…("); i > 0 {
		name = strings.TrimSpace(name[:i])
	}
	title := name + " · " + describeTargets(rs)
	return m.open(&menuModal{title: title, intro: intro, items: items})
}

type formReadyMsg struct {
	rs   []resource.Resource
	act  resource.Action
	form resource.Form
	err  error
}

func nameLines(m *Model, rs []resource.Resource, limit int) []line {
	th := m.th
	var out []line
	for i, r := range rs {
		if i == limit {
			out = append(out, line{{fmt.Sprintf("… and %d more", len(rs)-limit), th.fg(th.muted)}})
			break
		}
		l := line{{"• ", th.fg(th.muted)}, {kindLabel(r.Kind) + " ", th.fg(th.kindColor(r.Kind))}, {label(r), th.fg(th.text)}}
		if r.Name != "" && r.Name != r.ID {
			l.add("  "+r.ID, th.fg(th.muted))
		}
		out = append(out, l)
	}
	return out
}

// --- deletes ---------------------------------------------------------------------------------

type plansMsg struct{ plans []resource.DeletePlan }

// deleteFlow plans the deletes (cleanup steps, blockers, impact), shows the
// plan and runs it after confirmation. In read-only mode it is a dry run.
func (m *Model) deleteFlow(rs []resource.Resource) tea.Cmd {
	rs = slices.DeleteFunc(slices.Clone(rs), func(r resource.Resource) bool {
		sp := resource.SpecFor(r.Kind)
		if sp == nil || r.Missing {
			return true
		}
		_, ok := sp.Action("delete", r)
		return !ok
	})
	if len(rs) == 0 {
		return m.notify(toastWarn, "Nothing deletable selected")
	}
	sess := m.sess
	return tea.Batch(m.notify(toastInfo, "Checking what deleting "+describeTargets(rs)+" involves…"), func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		plans := make([]resource.DeletePlan, len(rs))
		var wg sync.WaitGroup
		sem := make(chan struct{}, 6)
		for i, r := range rs {
			wg.Go(func() {
				sem <- struct{}{}
				defer func() { <-sem }()
				p, err := resource.PlanDelete(ctx, sess, r)
				if err != nil {
					p = resource.DeletePlan{Target: r, Problems: []string{resource.ShortError(err)}}
				}
				plans[i] = p
			})
		}
		wg.Wait()
		return plansMsg{plans}
	})
}

func (m *Model) showPlans(plans []resource.DeletePlan) tea.Cmd {
	var runnable []resource.DeletePlan
	var blockers, targets []resource.Resource
	cleanup := false
	for _, p := range plans {
		targets = append(targets, p.Target)
		if p.Blocked() {
			for _, b := range p.Blockers {
				r := b.Res
				r.Note = b.Why
				blockers = append(blockers, r)
			}
			continue
		}
		runnable = append(runnable, p)
		cleanup = cleanup || len(p.Steps) > 0 || p.Final != nil
	}
	body := m.planLines(targets, plans)
	var buttons []string
	switch {
	case m.opts.ReadOnly:
		body = append([]line{{{"read-only mode – a dry run, nothing will be changed", m.th.fg(m.th.warn).Bold(true)}}, nil}, body...)
		buttons = []string{"Close"}
	case len(runnable) == 0:
		buttons = []string{"Cancel"}
	default:
		label := "Delete"
		if cleanup {
			label = "Clean up & delete"
		}
		if len(runnable) < len(plans) {
			label += fmt.Sprintf(" %d unblocked", len(runnable))
		} else if len(plans) > 1 {
			label += fmt.Sprintf(" %d", len(plans))
		}
		buttons = []string{"Cancel", label}
	}
	if len(blockers) > 0 {
		buttons = append(buttons, "Show blockers")
	}
	yes := ""
	if len(buttons) > 1 && buttons[1] != "Show blockers" {
		yes = buttons[1]
	}
	return m.open(&dialogModal{title: "delete · " + describeTargets(targets), body: body, buttons: buttons, yes: yes, danger: !m.opts.ReadOnly,
		choose: func(choice string) tea.Cmd {
			switch {
			case choice == "Show blockers":
				if b, ok := m.stack[0].(*browse); ok {
					m.stack = m.stack[:1]
					return b.openTemp(m, "More", &tab{id: "blockers", title: "Blockers", note: "WHY", rows: blockers, loaded: time.Now(),
						load: func(context.Context, *cloud.Session) ([]resource.Resource, error) { return blockers, nil }})
				}
			case strings.HasPrefix(choice, "Delete") || strings.HasPrefix(choice, "Clean up"):
				byRef := map[resource.Ref]resource.DeletePlan{}
				var rs []resource.Resource
				for _, p := range runnable {
					byRef[p.Target.Ref()] = p
					rs = append(rs, p.Target)
				}
				return m.execute(rs, "Deleting", func(ctx context.Context, r resource.Resource) error {
					return byRef[r.Ref()].Execute(ctx, m.sess, func(string) {})
				})
			}
			return nil
		}})
}

// planLines renders delete plans: steps, blockers, impact, notes.
func (m *Model) planLines(targets []resource.Resource, plans []resource.DeletePlan) []line {
	th := m.th
	var out []line
	add := func(l line) { out = append(out, l) }
	heading := func(text string, c any) {
		add(nil)
		st := th.fg(th.accent).Bold(true)
		switch c {
		case "bad":
			st = th.fg(th.bad).Bold(true)
		case "warn":
			st = th.fg(th.warn).Bold(true)
		}
		add(line{{text, st}})
	}
	add(line{{"Delete " + describeTargets(targets) + "?", th.fg(th.text).Bold(true)}})
	if len(targets) == 1 && targets[0].Name != "" {
		add(line{{targets[0].ID, th.fg(th.muted)}})
	} else if len(targets) > 1 {
		out = append(out, nameLines(m, targets, 8)...)
	}
	multi := len(plans) > 1
	prefix := func(p resource.DeletePlan) string {
		if multi {
			return label(p.Target) + ": "
		}
		return ""
	}

	var steps []string
	for _, p := range plans {
		if p.Blocked() {
			continue
		}
		for _, st := range p.Steps {
			steps = append(steps, prefix(p)+st.Desc)
		}
		if p.FinalDesc != "" {
			steps = append(steps, prefix(p)+p.FinalDesc)
		}
	}
	if len(steps) > 0 {
		heading("o9s will do this in order:", nil)
		for i, st := range steps {
			add(line{{fmt.Sprintf("  %d. ", i+1), th.fg(th.accent)}, {st, th.fg(th.text)}})
		}
	}

	var blocked, later []string
	for _, p := range plans {
		for _, b := range p.Blockers {
			blocked = append(blocked, fmt.Sprintf("%s%s %s – %s", prefix(p), kindLabel(b.Res.Kind), label(b.Res), b.Why))
		}
		if p.Blocked() {
			for _, st := range p.Steps {
				later = append(later, prefix(p)+st.Desc)
			}
		}
	}
	if len(blocked) > 0 {
		heading("Blocked – handle these first (they are not touched automatically):", "bad")
		for _, b := range blocked {
			add(line{{"  • ", th.fg(th.bad)}, {b, th.fg(th.text)}})
		}
		if len(later) > 0 {
			add(line{{"  Once unblocked, o9s would also:", th.fg(th.muted)}})
			for _, l := range later {
				add(line{{"  – " + l, th.fg(th.muted)}})
			}
		}
	}

	type agg struct {
		what, edge string
		names      []string
	}
	impacts := map[string]*agg{}
	var order []string
	for _, p := range plans {
		for _, im := range p.Impacts {
			k := im.Edge + "|" + im.What
			if impacts[k] == nil {
				impacts[k] = &agg{what: im.What, edge: im.Edge}
				order = append(order, k)
			}
			for _, it := range im.Items {
				impacts[k].names = append(impacts[k].names, label(it))
			}
		}
	}
	if len(order) > 0 {
		heading("Affected:", "warn")
		for _, k := range order {
			im := impacts[k]
			names := slices.Compact(im.names)
			shown := names
			if len(shown) > 4 {
				shown = append(slices.Clone(shown[:4]), fmt.Sprintf("+%d more", len(names)-4))
			}
			add(line{{"  • " + im.edge + fmt.Sprintf(" (%d): ", len(names)), th.fg(th.muted)},
				{strings.Join(shown, ", "), th.fg(th.text)}, {" – " + im.what, th.fg(th.muted)}})
		}
	}
	notes := false
	for _, p := range plans {
		for _, n := range p.Notes {
			if !notes {
				add(nil)
				notes = true
			}
			add(line{{prefix(p) + n, th.fg(th.muted)}})
		}
		for _, pr := range p.Problems {
			add(line{{"could not check everything – " + prefix(p) + pr, th.fg(th.warn)}})
		}
	}
	if len(steps) == 0 && len(blocked) == 0 && len(order) == 0 {
		add(nil)
		add(line{{"Nothing else depends on it.", th.fg(th.muted)}})
	}
	return out
}
