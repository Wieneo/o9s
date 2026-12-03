package ui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/Wieneo/o9s/internal/resource"
)

// describeTargets renders "fip 203.0.113.50" or "3 resources (2 fip, 1 volume)".
func describeTargets(rs []resource.Resource) string {
	if len(rs) == 1 {
		return kindLabel(rs[0].Kind) + " " + rs[0].Display()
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

// commonActions are the actions available on every one of rs (by ID).
func commonActions(rs []resource.Resource) []resource.Action {
	if len(rs) == 0 {
		return nil
	}
	var out []resource.Action
	for _, act := range resource.SpecFor(rs[0].Kind).ActionsFor(rs[0]) {
		if act.Single && len(rs) > 1 {
			continue
		}
		if !slices.ContainsFunc(rs, func(r resource.Resource) bool {
			sp := resource.SpecFor(r.Kind)
			_, ok := sp.Action(act.ID, r)
			return sp == nil || r.Missing || !ok
		}) {
			out = append(out, act)
		}
	}
	return out
}

func (a *App) showActions(rs []resource.Resource, after func()) {
	rs = slices.DeleteFunc(slices.Clone(rs), func(r resource.Resource) bool { return r.Missing || resource.SpecFor(r.Kind) == nil })
	acts := commonActions(rs)
	if len(acts) == 0 {
		a.flash(flashWarn, "no common actions for %s", describeTargets(rs))
		return
	}
	list := tview.NewList().ShowSecondaryText(false).SetHighlightFullLine(true).
		SetSelectedBackgroundColor(tcell.ColorAqua).SetSelectedTextColor(tcell.ColorBlack)
	width := 0
	for _, act := range acts {
		name := act.Name
		if len(rs) > 1 {
			name += fmt.Sprintf(" (%d)", len(rs))
		}
		width = max(width, len(name))
		if act.Danger {
			name = "[orangered]" + name + "[-]"
		}
		list.AddItem(name, "", act.Key, func() {
			a.closeModal("actions")
			a.runAction(rs, act, after)
		})
	}
	list.SetDoneFunc(func() { a.closeModal("actions") })
	title := fmt.Sprintf(" [%s::b]actions[-::-]: %s ", colorTitle, tview.Escape(describeTargets(rs)))
	if a.opts.ReadOnly {
		title += "[red::b](read-only)[-::-] "
	}
	list.SetBorder(true).SetBorderColor(colorBorder).SetTitle(title)
	a.openModal("actions", list, max(width+10, len(describeTargets(rs))+20), len(acts)+2)
}

// runAction confirms and executes an action on one or more resources.
// Deletes go through the dependency-aware delete flow.
func (a *App) runAction(rs []resource.Resource, act resource.Action, after func()) {
	if act.ID == "delete" {
		a.deleteResources(rs, after)
		return
	}
	if a.opts.ReadOnly {
		a.flash(flashWarn, "read-only mode: %s is disabled", strings.ToLower(act.Name))
		return
	}
	if act.Form != nil {
		a.showForm(rs, act, after)
		return
	}
	text := fmt.Sprintf("[::b]%s %s?[::-]\n\n%s", act.Name, tview.Escape(describeTargets(rs)), tview.Escape(listNames(rs, 15)))
	a.confirm(text, act.Name, act.Danger, func() {
		a.execute(rs, act.Verb, func(ctx context.Context, r resource.Resource, _ func(string)) error {
			act, _ := resource.SpecFor(r.Kind).Action(act.ID, r)
			if act.Run == nil {
				return fmt.Errorf("%s no longer applies", act.Name)
			}
			return act.Run(ctx, a.session, r)
		}, after)
	})
}

func listNames(rs []resource.Resource, limit int) string {
	var lines []string
	for i, r := range rs {
		if i == limit {
			lines = append(lines, fmt.Sprintf("… and %d more", len(rs)-limit))
			break
		}
		line := "• " + kindLabel(r.Kind) + " " + r.Display()
		if r.Name != "" && r.Name != r.ID {
			line += "  (" + r.ID + ")"
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// execute runs fn for each resource in the background (a few at a time),
// reports progress in the footer and a summary at the end.
func (a *App) execute(rs []resource.Resource, verb string, fn func(context.Context, resource.Resource, func(string)) error, after func()) {
	sess := a.session
	progress := func(msg string) { a.QueueUpdateDraw(func() { a.flash(flashInfo, "%s…", msg) }) }
	a.flash(flashInfo, "%s %s…", verb, describeTargets(rs))
	go func() {
		var (
			mu     sync.Mutex
			failed []string
			done   int
			wg     sync.WaitGroup
			sem    = make(chan struct{}, 4)
		)
		for _, r := range rs {
			wg.Go(func() {
				sem <- struct{}{}
				defer func() { <-sem }()
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
				defer cancel()
				err := fn(ctx, r, progress)
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					failed = append(failed, fmt.Sprintf("%s: %s", r.Display(), resource.ShortError(err)))
					return
				}
				done++
				if len(rs) > 1 {
					progress(fmt.Sprintf("%s %d/%d", verb, done, len(rs)))
				}
			})
		}
		wg.Wait()
		a.QueueUpdateDraw(func() {
			sess.Forget()
			switch {
			case len(failed) == 0 && len(rs) == 1:
				a.flash(flashOK, "%s %s: done", verb, describeTargets(rs))
			case len(failed) == 0:
				a.flash(flashOK, "%s %d resources: done", verb, len(rs))
			default:
				a.flash(flashErr, "%d of %d failed – %s", len(failed), len(rs), strings.Join(failed, "; "))
			}
			if after != nil {
				after()
			}
		})
	}()
}

// deleteResources plans the deletes (cleanup steps, blockers, impacts),
// shows the plan and runs it after confirmation. In read-only mode the
// plan is shown as a dry run.
func (a *App) deleteResources(rs []resource.Resource, after func()) {
	rs = slices.DeleteFunc(slices.Clone(rs), func(r resource.Resource) bool {
		sp := resource.SpecFor(r.Kind)
		if sp == nil || r.Missing {
			return true
		}
		_, ok := sp.Action("delete", r)
		return !ok
	})
	if len(rs) == 0 {
		a.flash(flashWarn, "nothing deletable selected")
		return
	}
	a.flash(flashInfo, "checking what deleting %s involves…", describeTargets(rs))
	sess := a.session
	go func() {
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
		a.QueueUpdateDraw(func() { a.showDeletePlans(plans, after) })
	}()
}

func (a *App) showDeletePlans(plans []resource.DeletePlan, after func()) {
	var runnable []resource.DeletePlan
	var blockers []resource.Resource
	cleanup := false
	for _, p := range plans {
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
	var targets []resource.Resource
	for _, p := range plans {
		targets = append(targets, p.Target)
	}
	body := planText(targets, plans)

	var buttons []string
	switch {
	case a.opts.ReadOnly:
		body = "[red::b]read-only mode – this is a dry run, nothing will be changed[-::-]\n\n" + body
		buttons = []string{"Close"}
	case len(runnable) == 0:
		buttons = []string{"Cancel", "Show blockers"}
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
	if len(blockers) > 0 && !slices.Contains(buttons, "Show blockers") {
		buttons = append(buttons[:1], append([]string{"Show blockers"}, buttons[1:]...)...)
	}
	a.dialog("delete "+describeTargets(targets), body, !a.opts.ReadOnly, buttons, func(label string) {
		switch {
		case label == "Show blockers":
			blk := slices.Clone(blockers)
			a.push(newStaticTableView(a, "blockers", "WHY", blk))
		case strings.HasPrefix(label, "Delete") || strings.HasPrefix(label, "Clean up"):
			byRef := map[resource.Ref]resource.DeletePlan{}
			var rs []resource.Resource
			for _, p := range runnable {
				byRef[p.Target.Ref()] = p
				rs = append(rs, p.Target)
			}
			a.execute(rs, "deleting", func(ctx context.Context, r resource.Resource, progress func(string)) error {
				return byRef[r.Ref()].Execute(ctx, a.session, progress)
			}, after)
		}
	})
}

// planText renders delete plans for the confirmation dialog.
func planText(targets []resource.Resource, plans []resource.DeletePlan) string {
	var b strings.Builder
	esc := tview.Escape
	fmt.Fprintf(&b, "[::b]Delete %s?[::-]\n", esc(describeTargets(targets)))
	if len(targets) == 1 {
		if t := targets[0]; t.Name != "" && t.Name != t.ID {
			fmt.Fprintf(&b, "[gray]%s[-]\n", t.ID)
		}
	} else {
		b.WriteString(esc(listNames(targets, 12)) + "\n")
	}
	multi := len(plans) > 1
	prefix := func(p resource.DeletePlan) string {
		if multi {
			return esc(p.Target.Display()) + ": "
		}
		return ""
	}

	var steps []string
	for _, p := range plans {
		if p.Blocked() {
			continue
		}
		for _, st := range p.Steps {
			steps = append(steps, prefix(p)+esc(st.Desc))
		}
		if p.FinalDesc != "" {
			steps = append(steps, prefix(p)+esc(p.FinalDesc))
		}
	}
	if len(steps) > 0 {
		b.WriteString("\n[orange::b]o9s will do this in order:[-::-]\n")
		for i, st := range capLines(steps, 20) {
			fmt.Fprintf(&b, "  %d. %s\n", i+1, st)
		}
	}

	var blocked []string
	for _, p := range plans {
		for _, bl := range p.Blockers {
			blocked = append(blocked, fmt.Sprintf("%s%s %s – %s", prefix(p), kindLabel(bl.Res.Kind), esc(bl.Res.Display()), esc(bl.Why)))
		}
	}
	if len(blocked) > 0 {
		b.WriteString("\n[orangered::b]Blocked – handle these first (they are not touched automatically):[-::-]\n")
		for _, l := range capLines(blocked, 15) {
			b.WriteString("  • " + l + "\n")
		}
		var later []string
		for _, p := range plans {
			if p.Blocked() {
				for _, st := range p.Steps {
					later = append(later, prefix(p)+esc(st.Desc))
				}
			}
		}
		if len(later) > 0 {
			b.WriteString("\n[gray]Once unblocked, o9s would also:[-]\n")
			for _, l := range capLines(later, 10) {
				b.WriteString("[gray]  – " + l + "[-]\n")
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
			key := im.Edge + "|" + im.What
			if impacts[key] == nil {
				impacts[key] = &agg{what: im.What, edge: im.Edge}
				order = append(order, key)
			}
			for _, it := range im.Items {
				impacts[key].names = append(impacts[key].names, it.Display())
			}
		}
	}
	if len(order) > 0 {
		b.WriteString("\n[yellow::b]Affected:[-::-]\n")
		for _, key := range order {
			im := impacts[key]
			names := slices.Compact(im.names)
			shown := names
			if len(shown) > 4 {
				shown = append(slices.Clone(shown[:4]), fmt.Sprintf("+%d more", len(names)-4))
			}
			fmt.Fprintf(&b, "  • %s (%d): %s – %s\n", esc(im.edge), len(names), esc(strings.Join(shown, ", ")), esc(im.what))
		}
	}
	for _, p := range plans {
		for _, n := range p.Notes {
			fmt.Fprintf(&b, "\n[gray]%s%s[-]", prefix(p), esc(n))
		}
		for _, pr := range p.Problems {
			fmt.Fprintf(&b, "\n[gray]could not check everything – %s%s[-]", prefix(p), esc(pr))
		}
	}
	if len(steps) == 0 && len(blocked) == 0 && len(order) == 0 {
		b.WriteString("\n[gray]Nothing else depends on it.[-]")
	}
	return strings.TrimRight(b.String(), "\n")
}

func capLines(lines []string, n int) []string {
	if len(lines) <= n {
		return lines
	}
	return append(slices.Clone(lines[:n]), fmt.Sprintf("… and %d more", len(lines)-n))
}

// showForm asks for an action's parameters (pre-filled from the first
// resource) and applies them to all targets.
func (a *App) showForm(rs []resource.Resource, act resource.Action, after func()) {
	sess := a.session
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		f, err := act.Form(ctx, sess, rs[0])
		a.QueueUpdateDraw(func() {
			if err != nil {
				a.flash(flashErr, "%s: %s", act.Name, resource.ShortError(err))
				return
			}
			a.formDialog(rs, act, f, after)
		})
	}()
}

func (a *App) formDialog(rs []resource.Resource, act resource.Action, f resource.Form, after func()) {
	const name = "form"
	bg := tcell.ColorDarkSlateGray
	values := map[string]string{}
	form := tview.NewForm()
	form.SetBackgroundColor(bg)
	form.SetFieldBackgroundColor(tcell.ColorBlack).SetFieldTextColor(tcell.ColorWhite).SetLabelColor(tcell.ColorOrange)
	form.SetButtonStyle(tcell.StyleDefault.Background(tcell.ColorDimGray).Foreground(tcell.ColorWhite))
	form.SetButtonActivatedStyle(tcell.StyleDefault.Background(tcell.ColorWhite).Foreground(tcell.ColorBlack))
	for _, fld := range f.Fields {
		values[fld.Key] = fld.Value
		switch {
		case fld.Bool:
			form.AddCheckbox(fld.Label, fld.Value == "true", func(c bool) { values[fld.Key] = fmt.Sprint(c) })
		case len(fld.Options) > 0:
			form.AddDropDown(fld.Label, fld.Options, max(0, slices.Index(fld.Options, fld.Value)), func(opt string, _ int) {
				values[fld.Key] = opt
			})
		default:
			form.AddInputField(fld.Label, fld.Value, 50, nil, func(t string) { values[fld.Key] = t })
		}
	}
	closeForm := func() { a.closeModal(name) }
	form.AddButton("Cancel", closeForm)
	form.AddButton("Apply", func() {
		closeForm()
		a.execute(rs, act.Verb, func(ctx context.Context, r resource.Resource, _ func(string)) error {
			return act.RunWith(ctx, a.session, r, values)
		}, after)
	})
	form.SetCancelFunc(closeForm)

	intro := tview.NewTextView().SetDynamicColors(true).SetWordWrap(true)
	text := tview.Escape(f.Intro)
	if len(rs) > 1 {
		text = fmt.Sprintf("[::b]Applies to %s:[::-]\n%s\n\n%s", tview.Escape(describeTargets(rs)), tview.Escape(listNames(rs, 8)), text)
	}
	intro.SetText(text).SetBackgroundColor(bg)
	intro.SetBorderPadding(1, 0, 2, 2)
	introLines := 2 + len(f.Intro)/90 + strings.Count(text, "\n")
	box := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(intro, introLines+1, 0, false).
		AddItem(form, 0, 1, true)
	box.SetBorder(true).SetBorderColor(tcell.ColorWhite).SetBackgroundColor(bg).
		SetTitle(fmt.Sprintf(" %s: %s ", tview.Escape(act.Name), tview.Escape(describeTargets(rs))))
	a.openModal(name, box, 100, introLines+len(f.Fields)*2+6)
}
