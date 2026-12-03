package ui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/Wieneo/o9s/internal/resource"
)

// center wraps p in a flex layout that centres it with the given size.
func center(p tview.Primitive, width, height int) tview.Primitive {
	return tview.NewFlex().
		AddItem(nil, 0, 1, false).
		AddItem(tview.NewFlex().SetDirection(tview.FlexRow).
			AddItem(nil, 0, 1, false).
			AddItem(p, height, 0, true).
			AddItem(nil, 0, 1, false), width, 0, true).
		AddItem(nil, 0, 1, false)
}

func (a *App) openModal(name string, p tview.Primitive, width, height int) {
	a.root.AddPage(name, center(p, width, height), true, true)
	a.SetFocus(p)
}

func (a *App) closeModal(name string) {
	a.root.RemovePage(name)
	if t := a.top(); t != nil {
		a.SetFocus(t)
	}
}

// dialog shows text with buttons; done receives the chosen label ("" on
// esc). The first button is focused, so dangerous choices go last.
func (a *App) dialog(title, body string, danger bool, buttons []string, done func(label string)) {
	bg := tcell.ColorDarkSlateGray
	if danger {
		bg = tcell.NewRGBColor(95, 0, 0)
	}
	tv := tview.NewTextView().SetDynamicColors(true).SetWordWrap(true).SetText(body)
	tv.SetBackgroundColor(bg).SetBorderPadding(1, 0, 2, 2)
	form := tview.NewForm().SetButtonsAlign(tview.AlignCenter)
	form.SetBackgroundColor(bg)
	form.SetButtonStyle(tcell.StyleDefault.Background(tcell.ColorDimGray).Foreground(tcell.ColorWhite))
	form.SetButtonActivatedStyle(tcell.StyleDefault.Background(tcell.ColorWhite).Foreground(tcell.ColorBlack))
	for _, b := range buttons {
		form.AddButton(b, func() {
			a.closeModal("dialog")
			done(b)
		})
	}
	form.SetCancelFunc(func() {
		a.closeModal("dialog")
		done("")
	})
	box := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(tv, 0, 1, false).AddItem(form, 3, 0, true)
	box.SetBorder(true).SetBorderColor(tcell.ColorWhite).SetTitle(" " + title + " ").SetBackgroundColor(bg)

	const width = 110
	lines := 0
	for _, l := range strings.Split(body, "\n") {
		lines += 1 + len(l)/(width-8)
	}
	_, _, _, screenH := a.root.GetRect()
	maxH := 40
	if screenH > 10 {
		maxH = min(maxH, screenH-2)
	}
	a.openModal("dialog", box, width, min(max(lines+6, 9), maxH))
}

// confirm asks before a mutating action. Cancel is focused by default.
func (a *App) confirm(text, okLabel string, danger bool, onYes func()) {
	a.dialog("confirm", text, danger, []string{"Cancel", okLabel}, func(label string) {
		if label == okLabel {
			onYes()
		}
	})
}

func (a *App) showHelp() {
	var b strings.Builder
	section := func(title string, rows [][2]string) {
		fmt.Fprintf(&b, "[orange::b]%s[-::-]\n", title)
		for _, r := range rows {
			fmt.Fprintf(&b, "  [%s]%-12s[white] %s\n", colorKey, r[0], r[1])
		}
		b.WriteString("\n")
	}
	section("GENERAL", [][2]string{
		{":<resource>", "switch resource view, e.g. :lb, :srv, :amp, :fip (tab completes)"},
		{":<res> <txt>", "switch and filter, e.g. :srv web"},
		{":find <q>", "what is this? IP, ID, MAC or text across all resources (also :<ip>, :<id>)"},
		{":orphans", "leftovers: unattached FIPs/volumes, unused ports/groups, broken LBs, dead shoots"},
		{":clusters", "Kubernetes clusters / Gardener shoots found in the project"},
		{"/", "filter rows (esc clears)"},
		{"0", "toggle current project / all projects (admin)"},
		{"esc", "back"},
		{"?", "this help"},
		{":q, ctrl-c", "quit"},
	})
	section("TABLES", [][2]string{
		{"enter", "relations tree (projects/clouds: switch)"},
		{"d", "describe (YAML)"},
		{"l", "console log (servers)"},
		{"a", "actions menu (on all marked rows)"},
		{"ctrl-d", "delete – shows cleanup steps, blockers and impact first"},
		{"space", "mark row (multi-select), ctrl-a marks all, esc clears"},
		{"s", "LB health: Octavia status tree – listeners, pools, members (on load balancers)"},
		{"c", "copy ID (of all marked rows)"},
		{"N / A / S", "sort by name / age / status"},
		{"ctrl-w", "toggle short / full IDs"},
		{"ctrl-r", "refresh"},
	})
	section("RELATIONS TREE", [][2]string{
		{"enter/space", "expand / collapse (loads lazily)"},
		{"→ / ←", "expand / collapse or go to parent"},
		{"o", "open: group → table of those resources, resource → new tree"},
		{"e", "show / hide empty relations"},
		{"d a l s c", "describe, actions, console log (servers), LB health, copy ID"},
		{"ctrl-d", "delete"},
		{"ctrl-r", "reload node"},
	})
	var kinds []string
	for _, sp := range resource.All() {
		if sp.List == nil {
			continue
		}
		names := append([]string{sp.Plural}, sp.Aliases...)
		names = slices.DeleteFunc(names, func(n string) bool { return n == string(sp.Kind) && n != sp.Plural })
		kinds = append(kinds, fmt.Sprintf("  [aqua]%-16s[white] %s", sp.Plural, strings.Join(names[1:], ", ")))
	}
	fmt.Fprintf(&b, "[orange::b]RESOURCES[-::-]\n%s\n", strings.Join(kinds, "\n"))

	tv := tview.NewTextView().SetDynamicColors(true).SetText(b.String()).SetScrollable(true)
	tv.SetBorder(true).SetBorderColor(colorBorder).SetTitle(fmt.Sprintf(" [%s::b]help[-::-] ", colorTitle))
	tv.SetInputCapture(func(ev *tcell.EventKey) *tcell.EventKey {
		if ev.Key() == tcell.KeyEscape || ev.Rune() == 'q' || ev.Rune() == '?' {
			a.closeModal("help")
			return nil
		}
		return ev
	})
	_, _, _, screenH := a.root.GetRect()
	height := strings.Count(b.String(), "\n") + 3
	if screenH > 10 {
		height = min(height, screenH-2)
	}
	a.openModal("help", tv, 100, height)
}
