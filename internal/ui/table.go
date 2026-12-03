package ui

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/Wieneo/o9s/internal/cloud"
	"github.com/Wieneo/o9s/internal/resource"
)

type lister func(ctx context.Context, s *cloud.Session) ([]resource.Resource, error)

// tableView lists resources: a top-level kind, the targets of one relation
// (drill-down from the tree), or a mixed result list (find, orphans).
type tableView struct {
	*tview.Table
	app    *App
	spec   *resource.Spec
	label  string
	source lister
	isRoot bool
	// noteHeader, if set, adds a column with each resource's Note (find
	// match reasons, orphan reasons, blockers).
	noteHeader string
	// manual disables auto-refresh for expensive views.
	manual bool

	all        []resource.Resource
	rows       []resource.Resource
	marks      map[resource.Ref]bool
	projects   map[string]string
	filterText string
	sortCol    string
	sortDesc   bool

	seq     int
	loading bool
	loaded  bool
	err     error
	cancel  context.CancelFunc
	ticker  *time.Ticker
	done    chan struct{}
}

func newTableView(a *App, sp *resource.Spec, label string, src lister) *tableView {
	t := &tableView{
		Table:  tview.NewTable(),
		app:    a,
		spec:   sp,
		label:  label,
		source: src,
		marks:  map[resource.Ref]bool{},
	}
	t.SetFixed(1, 0).SetSelectable(true, false).SetSeparator(' ')
	t.SetSelectedStyle(tcell.StyleDefault.Background(colorOK).Foreground(tcell.ColorBlack).Bold(true))
	t.SetBorder(true).SetBorderColor(colorBorder).SetBorderPadding(0, 0, 1, 1)
	t.SetInputCapture(t.keys)
	t.SetSelectionChangedFunc(func(int, int) {
		if a.top() == t {
			a.updateChrome() // hints follow the selected row's kind
		}
	})
	t.SetSelectedFunc(func(row, _ int) {
		if r, ok := t.selected(); ok {
			a.openResource(r)
		}
	})
	t.updateTitle()
	return t
}

// mixedSpec backs views whose rows have different kinds.
func mixedSpec(name string) *resource.Spec {
	return &resource.Spec{Kind: resource.Kind(name), Plural: name, Scoped: true}
}

// newResultView shows a computed list of mixed resources (find, orphans).
func newResultView(a *App, label, noteHeader string, src lister) *tableView {
	t := newTableView(a, mixedSpec(label), label, src)
	t.noteHeader, t.manual, t.isRoot = noteHeader, true, true
	return t
}

// newStaticTableView shows a fixed list (e.g. delete blockers).
func newStaticTableView(a *App, label, noteHeader string, rs []resource.Resource) *tableView {
	t := newTableView(a, mixedSpec(label), label, func(context.Context, *cloud.Session) ([]resource.Resource, error) { return rs, nil })
	t.noteHeader, t.manual = noteHeader, true
	t.spec.Scoped = false
	return t
}

func (t *tableView) pseudo() bool { return resource.SpecFor(t.spec.Kind) == nil }

func (t *tableView) crumb() string { return t.label }

func (t *tableView) hints() []hint {
	hs := []hint{{"enter", "relations"}, {"d", "describe"}, {"a", "actions"}, {"ctrl-d", "delete"}, {"space", "mark"}, {"c", "copy id"}}
	switch t.spec.Kind {
	case resource.KindProject, resource.KindCloud:
		hs = []hint{{"enter", "switch"}, {"d", "describe"}, {"c", "copy id"}}
	case resource.KindCluster:
		hs = []hint{{"enter", "relations"}, {"d", "describe"}}
	default:
		kind := t.spec.Kind
		if r, ok := t.selected(); ok {
			kind = r.Kind
		}
		hs = append(hs, kindHints(kind)...)
	}
	hs = append(hs, hint{"/", "filter"}, hint{"ctrl-r", "refresh"}, hint{"N/A/S", "sort"}, hint{"ctrl-w", "wide ids"})
	if t.spec.Scoped {
		hs = append(hs, hint{"0", "all projects"})
	}
	return hs
}

func (t *tableView) filter() string { return t.filterText }

func (t *tableView) setFilter(f string) {
	t.filterText = f
	t.render()
}

// marked returns the marked resources in display order.
func (t *tableView) marked() []resource.Resource {
	var out []resource.Resource
	for _, r := range t.rows {
		if t.marks[r.Ref()] {
			out = append(out, r)
		}
	}
	return out
}

func (t *tableView) hasMarks() bool { return len(t.marks) > 0 }

func (t *tableView) clearMarks() {
	clear(t.marks)
	t.render()
}

// targets are the marked rows, or the current row.
func (t *tableView) targets() []resource.Resource {
	if m := t.marked(); len(m) > 0 {
		return m
	}
	if r, ok := t.selected(); ok {
		return []resource.Resource{r}
	}
	return nil
}

func (t *tableView) start() {
	t.load(false)
	if t.manual {
		return
	}
	t.done = make(chan struct{})
	t.ticker = time.NewTicker(t.app.opts.Refresh)
	go func(tick <-chan time.Time, done chan struct{}) {
		for {
			select {
			case <-done:
				return
			case <-tick:
				t.app.QueueUpdateDraw(func() {
					if !t.loading && !t.app.modalOpen() {
						t.load(false)
					}
				})
			}
		}
	}(t.ticker.C, t.done)
}

func (t *tableView) stop() {
	if t.ticker != nil {
		t.ticker.Stop()
		close(t.done)
		t.ticker = nil
	}
	if t.cancel != nil {
		t.cancel()
	}
}

// load fetches the rows in the background. force drops cached lookups.
func (t *tableView) load(force bool) {
	sess := t.app.session
	if force {
		sess.Forget()
	}
	if t.cancel != nil {
		t.cancel()
	}
	t.seq++
	seq := t.seq
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.cancel = cancel
	t.loading = true
	t.updateTitle()
	go func() {
		defer cancel()
		res, err := t.source(ctx, sess)
		var projects map[string]string
		if t.spec.Scoped && sess.AllProjects() {
			projects = resource.ProjectNames(ctx, sess)
		}
		t.app.QueueUpdateDraw(func() {
			if seq != t.seq {
				return
			}
			t.loading = false
			if err != nil && ctx.Err() == context.Canceled {
				return
			}
			if err != nil && len(res) == 0 {
				t.err = err
				t.app.flash(flashErr, "%s: %s", t.label, resource.ShortError(err))
				t.updateTitle()
				if !t.loaded {
					t.render()
				}
				return
			}
			if err != nil {
				t.app.flash(flashWarn, "%s: %s", t.label, resource.ShortError(err))
			}
			t.err, t.loaded = nil, true
			t.all, t.projects = res, projects
			// Forget marks of resources that are gone.
			present := map[resource.Ref]bool{}
			for _, r := range res {
				present[r.Ref()] = true
			}
			maps.DeleteFunc(t.marks, func(ref resource.Ref, _ bool) bool { return !present[ref] })
			t.render()
		})
	}()
}

func (t *tableView) updateTitle() {
	scope := t.app.session.ProjectName
	if t.spec.Scoped && t.app.session.AllProjects() {
		scope = "all"
	}
	if !t.isRoot || !t.spec.Scoped {
		scope = ""
	}
	title := fmt.Sprintf(" [%s::b]%s", colorTitle, tview.Escape(t.label))
	if scope != "" {
		title += fmt.Sprintf("([fuchsia::b]%s[%s::b])", tview.Escape(scope), colorTitle)
	}
	title += fmt.Sprintf("[%s::b][%d][-::-] ", colorCount, len(t.rows))
	if n := len(t.marks); n > 0 {
		title += fmt.Sprintf("[fuchsia::b]%d marked[-::-] ", n)
	}
	if t.filterText != "" {
		title += fmt.Sprintf("[%s::b]</%s>[-::-] ", colorFilter, tview.Escape(t.filterText))
	}
	if t.loading {
		title += "[gray]⟳ [-]"
	}
	if t.err != nil {
		title += "[orangered::b]error [-::-]"
	}
	t.SetTitle(title)
}

func (t *tableView) columns() ([]string, func(r resource.Resource) []string) {
	var cols []string
	var cells func(r resource.Resource) []string
	mixed := t.pseudo() || slices.ContainsFunc(t.all, func(r resource.Resource) bool { return r.Kind != t.spec.Kind })
	if mixed {
		cols = []string{"KIND", "NAME", "ID", "STATUS", "INFO"}
		cells = func(r resource.Resource) []string {
			name := r.Name
			if r.Missing {
				name = "(not found)"
			}
			return []string{kindLabel(r.Kind), name, r.ID, r.Status, r.Info}
		}
	} else {
		cols = t.spec.Columns
		n := len(cols)
		cells = func(r resource.Resource) []string {
			if len(r.Cells) == n {
				return r.Cells
			}
			return append([]string{r.Display(), r.ID, r.Status}, make([]string, max(0, n-3))...)[:n]
		}
	}
	if t.noteHeader != "" {
		inner := cells
		cols = append([]string{cols[0], cols[1], t.noteHeader}, cols[2:]...)
		cells = func(r resource.Resource) []string {
			c := inner(r)
			return append([]string{c[0], c[1], r.Note}, c[2:]...)
		}
	}
	// Kubernetes/Gardener context goes right after the name so it stays
	// visible on wide tables; it is hidden when no row has any.
	if t.spec.Kind != resource.KindCluster && t.spec.Kind != resource.KindProject && t.spec.Kind != resource.KindCloud {
		inner := cells
		at := slices.Index(cols, "NAME") + 1
		if at == 0 {
			at = 1
		}
		cols = slices.Insert(slices.Clone(cols), at, "K8S")
		cells = func(r resource.Resource) []string {
			return slices.Insert(slices.Clone(inner(r)), at, resource.K8sLabel(r))
		}
	}
	if t.spec.Scoped && t.app.session.AllProjects() {
		inner := cells
		cols = append([]string{"PROJECT"}, cols...)
		cells = func(r resource.Resource) []string {
			name := t.projects[r.ProjectID]
			if name == "" {
				name = resource.Short(r.ProjectID)
			}
			return append([]string{name}, inner(r)...)
		}
	}
	return cols, cells
}

func (t *tableView) render() {
	prev, hadPrev := t.selected()
	prevRow, _ := t.GetSelection()

	cols, cells := t.columns()

	// Filter.
	t.rows = t.rows[:0]
	needle := strings.ToLower(t.filterText)
	for _, r := range t.all {
		if needle == "" || strings.Contains(strings.ToLower(strings.Join(cells(r), " ")), needle) {
			t.rows = append(t.rows, r)
		}
	}
	// Sort.
	slices.SortStableFunc(t.rows, func(x, y resource.Resource) int {
		var c int
		switch t.sortCol {
		case "AGE":
			c = x.Created.Compare(y.Created) * -1
		case "STATUS":
			c = cmp.Compare(x.Status, y.Status)
		}
		if c == 0 && t.pseudo() && t.sortCol == "" {
			c = cmp.Compare(x.Kind, y.Kind)
		}
		if c == 0 {
			c = cmp.Compare(strings.ToLower(x.Display()), strings.ToLower(y.Display()))
		}
		if t.sortDesc {
			c = -c
		}
		return c
	})

	// Hide columns that are empty for every row (e.g. HOST for non-admins).
	all := make([][]string, len(t.rows))
	for i, r := range t.rows {
		all[i] = cells(r)
	}
	var keep []int
	idLike := map[int]bool{}
	for c, name := range cols {
		if name == "NAME" || name == "ID" || len(t.rows) == 0 || slices.ContainsFunc(all, func(row []string) bool { return row[c] != "" }) {
			keep = append(keep, c)
		}
		// Columns holding only UUIDs are shortened unless in wide mode.
		idLike[c] = len(t.rows) > 0 && !slices.ContainsFunc(all, func(row []string) bool {
			return row[c] != "" && !resource.IsUUID(row[c])
		})
	}

	t.Clear()
	for i, c := range keep {
		name := cols[c]
		if name == t.sortCol || (t.sortCol == "" && name == "NAME") {
			name += map[bool]string{true: "↓", false: "↑"}[t.sortDesc]
		}
		t.SetCell(0, i, tview.NewTableCell(name).SetTextColor(tcell.ColorWhite).
			SetAttributes(tcell.AttrBold).SetSelectable(false).SetExpansion(map[bool]int{true: 1, false: 0}[i == len(keep)-1]))
	}
	for row, r := range t.rows {
		color := statusColor(r.Status)
		marked := t.marks[r.Ref()]
		if marked {
			color = tcell.ColorFuchsia
		}
		for i, c := range keep {
			text := all[row][c]
			if i == 0 {
				text = map[bool]string{true: "✓ ", false: "  "}[marked] + text
			}
			maxW := 60
			switch {
			case cols[c] == t.noteHeader:
				maxW = 90
			case idLike[c] && !t.app.wide:
				maxW = 9
			case cols[c] == "K8S":
				maxW = 48
			}
			t.SetCell(row+1, i, tview.NewTableCell(tview.Escape(text)).SetTextColor(color).SetMaxWidth(maxW))
		}
	}
	if len(t.rows) == 0 {
		msg := "no resources"
		switch {
		case !t.loaded && t.err == nil:
			msg = "loading…"
		case t.err != nil:
			msg = resource.ShortError(t.err)
		case t.filterText != "":
			msg = "nothing matches the filter"
		}
		t.SetCell(1, 0, tview.NewTableCell(msg).SetTextColor(tcell.ColorGray).SetSelectable(false))
	}

	// Restore the selection by identity, else by position.
	sel := -1
	if hadPrev {
		sel = slices.IndexFunc(t.rows, func(r resource.Resource) bool { return r.Ref() == prev.Ref() })
	}
	if sel < 0 {
		sel = min(max(prevRow-1, 0), len(t.rows)-1)
	}
	if sel >= 0 {
		t.Select(sel+1, 0)
	}
	t.updateTitle()
}

func (t *tableView) selected() (resource.Resource, bool) {
	row, _ := t.GetSelection()
	if row < 1 || row > len(t.rows) {
		return resource.Resource{}, false
	}
	return t.rows[row-1], true
}

func (t *tableView) keys(ev *tcell.EventKey) *tcell.EventKey {
	r, ok := t.selected()
	reload := func() { t.load(true) }
	switch ev.Key() {
	case tcell.KeyCtrlR:
		t.load(true)
		return nil
	case tcell.KeyCtrlW:
		t.app.wide = !t.app.wide
		t.render()
		t.app.flash(flashInfo, "%s IDs", map[bool]string{true: "full", false: "short"}[t.app.wide])
		return nil
	case tcell.KeyCtrlD:
		if ts := t.targets(); len(ts) > 0 {
			t.app.deleteResources(ts, reload)
		}
		return nil
	case tcell.KeyCtrlA:
		// Mark all visible rows, or clear when they are all marked already.
		all := len(t.rows) > 0 && !slices.ContainsFunc(t.rows, func(r resource.Resource) bool { return !t.marks[r.Ref()] })
		for _, r := range t.rows {
			if all {
				delete(t.marks, r.Ref())
			} else {
				t.marks[r.Ref()] = true
			}
		}
		t.render()
		return nil
	case tcell.KeyRune:
		switch ev.Rune() {
		case ' ':
			if ok && t.spec.Kind != resource.KindProject && t.spec.Kind != resource.KindCloud {
				if t.marks[r.Ref()] {
					delete(t.marks, r.Ref())
				} else {
					t.marks[r.Ref()] = true
				}
				row, _ := t.GetSelection()
				t.render()
				t.Select(min(row+1, len(t.rows)), 0)
			}
			return nil
		case 'd', 'y':
			if ok {
				t.app.describe(r)
			}
			return nil
		case 'l':
			if ok {
				t.app.logs(r)
			}
			return nil
		case 's':
			if ok {
				t.app.lbStatus(r)
			}
			return nil
		case 'a':
			if ts := t.targets(); len(ts) > 0 {
				t.app.showActions(ts, reload)
			}
			return nil
		case 'c':
			if ts := t.targets(); len(ts) > 0 {
				var ids []string
				for _, x := range ts {
					ids = append(ids, x.ID)
				}
				t.app.copy(strings.Join(ids, "\n"))
			}
			return nil
		case 'N', 'A', 'S':
			col := map[rune]string{'N': "NAME", 'A': "AGE", 'S': "STATUS"}[ev.Rune()]
			if t.sortCol == col || (col == "NAME" && t.sortCol == "") {
				t.sortDesc = !t.sortDesc
			} else {
				t.sortDesc = false
			}
			t.sortCol = col
			t.render()
			return nil
		}
	}
	return ev
}
