package tui

import (
	"context"
	"fmt"
	"image/color"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/Wieneo/o9s/internal/cloud"
	"github.com/Wieneo/o9s/internal/resource"
)

// browse is the main screen: three columns you move through from left to
// right – kinds → resources → relations – like Finder's column view.
// → always goes one step deeper, ← one step back.

const (
	paneKinds = iota
	paneList
	paneRelations
)

// tab is one list: a resource kind, orphans or search results.
type tab struct {
	id, title string
	kind      resource.Kind // "" for mixed lists
	note      string        // header of the Note column (mixed lists)
	load      func(context.Context, *cloud.Session) ([]resource.Resource, error)
	// lazy lists are scans across many kinds (orphans, consistency,
	// clusters). They run once the sidebar's lists have loaded – reusing
	// them, so they cost hardly any requests – then only on r, never on the
	// auto-refresh timer. about says what they do.
	lazy  bool
	about string

	rows     []resource.Resource
	err      error
	loading  bool
	loaded   time.Time
	seq      int
	cursor   int
	offset   int
	marks    map[resource.Ref]bool // multi-select
	sortCol  string                // column title to sort by ("" = kind and name)
	sortDesc bool
}

func kindTab(sp *resource.Spec) *tab {
	title := kindTitles[sp.Kind]
	if title == "" {
		title = sp.Plural
	}
	t := &tab{id: sp.Plural, title: title, kind: sp.Kind, load: sp.List}
	if sp.Kind == resource.KindCluster {
		t.lazy = true
		t.about = "Finds Kubernetes clusters (Gardener, kOps) in the metadata and tags of servers, volumes, ports, " +
			"networks, load balancers and floating IPs."
	}
	return t
}

// navItem is a sidebar entry: a group header or a list.
type navItem struct {
	group string
	tab   *tab
}

type listMsg struct {
	id   string
	seq  int
	rows []resource.Resource
	err  error
}

type previewMsg struct {
	ref   resource.Ref
	edges []previewEdge
}

type lazyMsg struct {
	ref   resource.Ref
	idx   int
	items []resource.Resource
	err   error
}

type previewEdge struct {
	name    string
	lazy    bool // expensive reverse lookups: loaded on request
	loading bool
	loaded  bool
	items   []resource.Resource
	err     error
}

type preview struct {
	loading bool
	edges   []previewEdge
	at      time.Time
}

type refreshTick struct{}

// projectPicker searches the user's projects and switches between them.
type projectPicker struct {
	on      bool
	input   textinput.Model
	rows    []resource.Resource
	loading bool
	err     error
	idx     int
}

type projectsMsg struct {
	rows []resource.Resource
	err  error
}

// jumpEntry remembers a place in the browser to return to.
type jumpEntry struct {
	tab   *tab
	group string // sidebar group, to restore a temporary list
	ref   resource.Ref
	label string
	focus int
}

type paletteEntry struct {
	label, hint string
	open        func(b *browse, m *Model) tea.Cmd
}

type browse struct {
	nav      []navItem
	sel      int // nav index of the current list
	focus    int
	filter   textinput.Model
	palette  textinput.Model
	filterOn bool
	palOn    bool
	palIdx   int
	previews map[resource.Ref]*preview
	relCur   int
	proj     projectPicker
	history  []jumpEntry  // where jumps came from, for esc
	landed   resource.Ref // where the last jump landed: selecting anything else collapses the path
	// scansStarted: the scans were started after the sidebar's lists loaded.
	scansStarted bool
	pending      *resource.Resource // jump target waiting for its list to load
}

var navGroups = []struct {
	name  string
	kinds []resource.Kind
}{
	{"Compute", []resource.Kind{resource.KindServer}},
	{"Network", []resource.Kind{resource.KindNetwork, resource.KindSubnet, resource.KindPort, resource.KindRouter, resource.KindFloatingIP, resource.KindSecGroup}},
	{"Load balancing", []resource.Kind{resource.KindLoadBalancer, resource.KindAmphora}},
	{"Storage", []resource.Kind{resource.KindVolume, resource.KindSnapshot}},
	{"Kubernetes", []resource.Kind{resource.KindCluster}},
}

func newBrowse(m *Model) *browse {
	b := &browse{previews: map[resource.Ref]*preview{}, focus: paneKinds}
	for _, g := range navGroups {
		b.nav = append(b.nav, navItem{group: g.name})
		for _, k := range g.kinds {
			if k == resource.KindAmphora && !m.sess.IsAdmin() {
				continue
			}
			b.nav = append(b.nav, navItem{tab: kindTab(resource.SpecFor(k))})
		}
	}
	b.nav = append(b.nav, navItem{group: "Health"},
		navItem{tab: &tab{id: "orphans", title: "Orphans", note: "REASON", load: resource.Orphans, lazy: true,
			about: "Looks for leftovers: unattached floating IPs and volumes, ports without devices, unused security " +
				"groups, idle routers, broken load balancers, stuck volumes and remains of deleted Kubernetes clusters."}},
		navItem{tab: &tab{id: "consistency", title: "Consistency", note: "FINDING", load: resource.Inconsistencies, lazy: true,
			about: "Compares what the services record: Cinder vs Nova volume attachments, stuck volume states, server " +
				"tasks and power states, and (admin) load balancers vs their amphorae."}})
	b.sel = 1 // Servers
	b.filter = newInput(m, "/ ", "filter…")
	b.proj.input = newInput(m, "› ", "project name or ID…")
	b.palette = newInput(m, "› ", "resource kind, IP, ID or text…")
	return b
}

func newInput(m *Model, prompt, placeholder string) textinput.Model {
	ti := textinput.New()
	ti.Prompt, ti.Placeholder = prompt, placeholder
	st := textinput.DefaultStyles(m.th.dark)
	st.Cursor.Blink = false
	st.Focused.Prompt = m.th.fg(m.th.accent)
	ti.SetStyles(st)
	return ti
}

func (b *browse) tab() *tab     { return b.nav[b.sel].tab }
func (b *browse) crumb() string { return b.tab().title }

func (b *browse) busy() bool {
	if b.proj.loading {
		return true
	}
	for _, n := range b.nav {
		if n.tab != nil && n.tab.loading {
			return true
		}
	}
	for _, p := range b.previews {
		if p.loading {
			return true
		}
	}
	return false
}

func (b *browse) keys() []key.Binding {
	var ks []key.Binding
	switch {
	case b.palOn, b.proj.on:
		return []key.Binding{keys.Select, keys.ClearInput}
	case b.filterOn:
		return []key.Binding{keys.ClearInput}
	case b.focus == paneKinds:
		ks = []key.Binding{keys.Move, keys.Deeper, keys.GoTo}
	case b.focus == paneRelations:
		// What the highlighted relation offers (the bottom line shows only
		// the first few keys, so they come first).
		ks = []key.Binding{keys.Move}
		if r, ok := b.relTarget(); ok {
			if !r.Missing {
				ks = append(ks, keys.Follow)
			}
			ks = append(ks, resourceKeys(r)...)
		}
		ks = append(ks, keys.Close)
	default:
		ks = []key.Binding{keys.Move}
		t := b.tab()
		if n := len(t.marks); n > 0 { // what can be done with the marked rows
			ts := b.targets()
			if len(commonActions(ts)) > 0 {
				ks = append(ks, key.NewBinding(key.WithKeys("a"), key.WithHelp("a", fmt.Sprintf("actions for %d marked", n))))
			}
			if !slices.ContainsFunc(ts, func(r resource.Resource) bool { return !canDelete(r) }) {
				ks = append(ks, key.NewBinding(key.WithKeys("ctrl+d"), key.WithHelp("ctrl+d", fmt.Sprintf("delete %d marked", n))))
			}
			ks = append(ks, keys.Mark, key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "clear marks")))
		} else if r, ok := b.selected(); ok {
			if hasRelations(r) {
				ks = append(ks, keys.Relations)
			}
			ks = append(ks, resourceKeys(r)...)
			ks = append(ks, keys.Mark)
		}
		ks = append(ks, keys.Filter, keySort, keys.Sidebar, keys.MarkAll)
	}
	if n := len(b.history); n > 0 { // esc returns to where the last jump came from
		ks = append(ks, key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "back to "+b.history[n-1].label)))
	}
	return append(ks, keys.GoTo, keys.Project, keys.Help, keys.Refresh, keys.PgUp, keys.PgDown, keys.Top, keys.Bottom)
}

func (b *browse) init(m *Model) tea.Cmd {
	// Load every list up front so the sidebar can show counts and health.
	var cmds []tea.Cmd
	for _, n := range b.nav {
		if n.tab != nil && !n.tab.lazy {
			cmds = append(cmds, b.load(m, n.tab))
		}
	}
	if m.opts.Refresh > 0 {
		cmds = append(cmds, tea.Tick(m.opts.Refresh, func(time.Time) tea.Msg { return refreshTick{} }))
	}
	return tea.Batch(cmds...)
}

func (b *browse) load(m *Model, t *tab) tea.Cmd {
	t.seq++
	t.loading = true
	seq, id, load, sess := t.seq, t.id, t.load, m.sess
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		rows, err := load(ctx, sess)
		return listMsg{id, seq, rows, err}
	}
}

// visible applies the filter to a list.
func (b *browse) visible(t *tab) []resource.Resource {
	q := strings.ToLower(strings.TrimSpace(b.filter.Value()))
	if q == "" || t != b.tab() {
		return t.rows
	}
	var out []resource.Resource
	for _, r := range t.rows {
		hay := strings.ToLower(strings.Join(append(slices.Clone(r.Cells), r.Name, r.ID, r.Note, resource.K8sLabel(r)), " "))
		if strings.Contains(hay, q) {
			out = append(out, r)
		}
	}
	return out
}

func (b *browse) selectedIn(t *tab) (resource.Resource, bool) {
	rows := b.visible(t)
	if t.cursor < 0 || t.cursor >= len(rows) {
		return resource.Resource{}, false
	}
	return rows[t.cursor], true
}

func (b *browse) selected() (resource.Resource, bool) { return b.selectedIn(b.tab()) }

// subject is what the relations column shows: the selected row.
func (b *browse) subject() (resource.Resource, bool) { return b.selected() }

// --- previews -------------------------------------------------------------------------------

// ensurePreview loads the relations of r unless they are cached. Relations
// are only fetched on request (→ / enter), never while scrolling.
func (b *browse) ensurePreview(m *Model, r resource.Resource) tea.Cmd {
	if !hasRelations(r) || b.fresh(r) {
		return nil
	}
	return b.loadPreview(m, r)
}

func hasRelations(r resource.Resource) bool {
	sp := resource.SpecFor(r.Kind)
	return !r.Missing && sp != nil && len(sp.Edges) > 0
}

func (b *browse) fresh(r resource.Resource) bool {
	p := b.previews[r.Ref()]
	return p != nil && (p.loading || time.Since(p.at) < 30*time.Second)
}

func (b *browse) loadPreview(m *Model, r resource.Resource) tea.Cmd {
	b.previews[r.Ref()] = &preview{loading: true}
	sess := m.sess
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		edges := resource.SpecFor(r.Kind).Edges
		out := make([]previewEdge, len(edges))
		var wg sync.WaitGroup
		for i, e := range edges {
			out[i] = previewEdge{name: e.Name, lazy: e.Lazy}
			if e.Lazy {
				continue
			}
			wg.Go(func() {
				items, err := e.Resolve(ctx, sess, r)
				if e.Quiet && resource.IsForbidden(err) {
					err = nil
				}
				out[i].items, out[i].err, out[i].loaded = items, err, true
			})
		}
		wg.Wait()
		return previewMsg{r.Ref(), slices.DeleteFunc(out, func(p previewEdge) bool {
			return p.loaded && len(p.items) == 0 && p.err == nil
		})}
	}
}

func (b *browse) loadLazy(m *Model, r resource.Resource, idx int) tea.Cmd {
	p := b.previews[r.Ref()]
	if p == nil || idx >= len(p.edges) || p.edges[idx].loading {
		return nil
	}
	p.edges[idx].loading = true
	name, sess := p.edges[idx].name, m.sess
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		for _, e := range resource.SpecFor(r.Kind).Edges {
			if e.Name == name {
				items, err := e.Resolve(ctx, sess, r)
				return lazyMsg{r.Ref(), idx, items, err}
			}
		}
		return lazyMsg{ref: r.Ref(), idx: idx}
	}
}

// relEntry is a selectable line in the relations column.
type relEntry struct {
	edge int
	item *resource.Resource // nil: a lazy relation to search
}

func (b *browse) relEntries() []relEntry {
	r, ok := b.subject()
	if !ok {
		return nil
	}
	p := b.previews[r.Ref()]
	if p == nil || p.loading {
		return nil
	}
	var out []relEntry
	for i, e := range p.edges {
		if e.lazy && !e.loaded {
			out = append(out, relEntry{edge: i})
			continue
		}
		for j := range e.items {
			out = append(out, relEntry{edge: i, item: &e.items[j]})
		}
	}
	return out
}

// --- update ---------------------------------------------------------------------------------

func (b *browse) update(m *Model, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case listMsg:
		for _, n := range b.nav {
			t := n.tab
			if t == nil || t.id != msg.id || t.seq != msg.seq {
				continue
			}
			prev, hadPrev := b.selectedIn(t)
			t.loading = false
			var cmds []tea.Cmd
			if msg.err != nil && len(msg.rows) == 0 {
				t.err = msg.err
			} else {
				t.err, t.rows, t.loaded = nil, msg.rows, time.Now()
				sortRows(t)
				if hadPrev {
					if i := slices.IndexFunc(b.visible(t), func(r resource.Resource) bool { return r.Ref() == prev.Ref() }); i >= 0 {
						t.cursor = i
					}
				}
				if msg.err != nil && t == b.tab() {
					cmds = append(cmds, m.report(toastWarn, t.title+": "+resource.ShortError(msg.err), resource.ErrorDetail(msg.err)))
				}
			}
			if b.pending != nil && t == b.tab() {
				cmds = append(cmds, b.resolvePending(m))
			}
			cmds = append(cmds, b.startScans(m))
			if t == b.tab() && b.focus == paneRelations {
				if r, ok := b.selected(); ok {
					cmds = append(cmds, b.ensurePreview(m, r))
				}
			}
			// Forget marks of rows that are gone.
			for ref := range t.marks {
				if !slices.ContainsFunc(t.rows, func(r resource.Resource) bool { return r.Ref() == ref }) {
					delete(t.marks, ref)
				}
			}
			return tea.Batch(cmds...)
		}
	case previewMsg:
		b.previews[msg.ref] = &preview{edges: msg.edges, at: time.Now()}
	case lazyMsg:
		if p := b.previews[msg.ref]; p != nil && msg.idx < len(p.edges) {
			e := &p.edges[msg.idx]
			e.loading, e.loaded, e.items, e.err = false, true, msg.items, msg.err
		}
	case refreshTick:
		cmds := []tea.Cmd{tea.Tick(m.opts.Refresh, func(time.Time) tea.Msg { return refreshTick{} })}
		if t := b.tab(); !t.loading && t.kind != "" && !t.lazy {
			cmds = append(cmds, b.load(m, t))
		}
		return tea.Batch(cmds...)
	case actionDoneMsg:
		t := b.tab()
		clear(t.marks)
		clear(b.previews)
		return b.load(m, t)
	case projectsMsg:
		b.proj.loading, b.proj.rows, b.proj.err = false, msg.rows, msg.err
		slices.SortFunc(b.proj.rows, func(x, y resource.Resource) int {
			return strings.Compare(strings.ToLower(x.Name), strings.ToLower(y.Name))
		})
	case tea.PasteMsg:
		var cmd tea.Cmd
		switch {
		case b.proj.on:
			b.proj.input, cmd = b.proj.input.Update(msg)
			b.proj.idx = 0
		case b.palOn:
			b.palette, cmd = b.palette.Update(msg)
			b.palIdx = 0
		case b.filterOn:
			b.filter, cmd = b.filter.Update(msg)
			t := b.tab()
			t.cursor, t.offset = 0, 0
		default:
			return nil
		}
		b.collapse()
		return tea.Batch(cmd, b.ensureScan(m))
	case tea.KeyPressMsg:
		cmd := b.key(m, msg)
		b.collapse()
		return tea.Batch(cmd, b.ensureScan(m))
	}
	return nil
}

func (b *browse) key(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	switch {
	case b.proj.on:
		return b.projectKey(m, msg)
	case b.palOn:
		return b.paletteKey(m, msg)
	case b.filterOn:
		return b.filterKey(m, msg)
	case key.Matches(msg, keys.Project):
		return b.openProjects(m)
	case key.Matches(msg, keys.GoTo):
		b.palOn, m.typing, b.palIdx = true, true, 0
		b.palette.SetValue("")
		return b.palette.Focus()
	}
	switch b.focus {
	case paneKinds:
		return b.kindsKey(m, msg)
	case paneRelations:
		return b.relationsKey(m, msg)
	}
	return b.listKey(m, msg)
}

func (b *browse) filterKey(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	switch msg.String() {
	case "esc":
		b.filter.SetValue("")
		fallthrough
	case "enter":
		b.filterOn, m.typing = false, false
		b.filter.Blur()
		return nil
	}
	var cmd tea.Cmd
	b.filter, cmd = b.filter.Update(msg)
	t := b.tab()
	t.cursor, t.offset = 0, 0
	return cmd
}

// selectNav switches the list shown next to the sidebar.
func (b *browse) selectNav(m *Model, i int) tea.Cmd {
	if i < 0 || i >= len(b.nav) || b.nav[i].tab == nil {
		return nil
	}
	b.sel = i
	b.filter.SetValue("")
	if t := b.tab(); t.loaded.IsZero() && !t.loading && !t.lazy { // scans wait for → (ensureScan)
		return b.load(m, t)
	}
	return nil
}

func (b *browse) kindsKey(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	step := func(dir int) tea.Cmd { // wraps around at both ends
		n := len(b.nav)
		for k, i := 1, b.sel; k < n; k++ {
			i = (i + dir + n) % n
			if b.nav[i].tab != nil {
				return b.selectNav(m, i)
			}
		}
		return nil
	}
	switch {
	case key.Matches(msg, keys.Up):
		return step(-1)
	case key.Matches(msg, keys.Down):
		return step(+1)
	case key.Matches(msg, keys.Deeper):
		b.focus = paneList
	case key.Matches(msg, keys.Back):
		return b.back(m)
	case key.Matches(msg, keys.Refresh):
		return b.load(m, b.tab())
	}
	return nil
}

func (b *browse) listKey(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	t := b.tab()
	rows := len(b.visible(t))
	move := func(to int) tea.Cmd {
		t.cursor = max(0, min(to, rows-1))
		return nil
	}
	switch {
	case key.Matches(msg, keys.Up):
		return move(t.cursor - 1)
	case key.Matches(msg, keys.Down):
		return move(t.cursor + 1)
	case key.Matches(msg, keys.PgUp):
		return move(t.cursor - 10)
	case key.Matches(msg, keys.PgDown):
		return move(t.cursor + 10)
	case key.Matches(msg, keys.Top):
		return move(0)
	case key.Matches(msg, keys.Bottom):
		return move(rows - 1)
	case key.Matches(msg, keys.Deeper) && b.tab().kind == resource.KindProject:
		if r, ok := b.selected(); ok {
			return m.switchProject(r)
		}
	case key.Matches(msg, keys.Deeper):
		if r, ok := b.selected(); ok && hasRelations(r) {
			b.focus, b.relCur = paneRelations, 0
			return b.ensurePreview(m, r)
		}
	case msg.String() == "esc" && len(t.marks) > 0:
		clear(t.marks)
	case msg.String() == "esc" && b.filter.Value() != "":
		b.filter.SetValue("")
	case key.Matches(msg, keys.Back):
		return b.back(m)
	case key.Matches(msg, keys.Mark):
		if r, ok := b.selected(); ok {
			if t.marks == nil {
				t.marks = map[resource.Ref]bool{}
			}
			if t.marks[r.Ref()] {
				delete(t.marks, r.Ref())
			} else {
				t.marks[r.Ref()] = true
			}
			return move(t.cursor + 1)
		}
	case key.Matches(msg, keySort) && len(t.rows) > 0:
		return b.sortMenu(m)
	case key.Matches(msg, keys.MarkAll):
		vis := b.visible(t)
		all := len(vis) > 0 && !slices.ContainsFunc(vis, func(r resource.Resource) bool { return !t.marks[r.Ref()] })
		if t.marks == nil {
			t.marks = map[resource.Ref]bool{}
		}
		for _, r := range vis {
			if all {
				delete(t.marks, r.Ref())
			} else {
				t.marks[r.Ref()] = true
			}
		}
	case key.Matches(msg, keys.Actions):
		if ts := b.targets(); len(ts) > 0 {
			return m.actionMenu(ts)
		}
	case key.Matches(msg, keys.Delete):
		if ts := b.targets(); len(ts) > 0 {
			return m.deleteFlow(ts)
		}
	case len(t.marks) == 0 && b.viewKey(msg) != nil:
		r, _ := b.selected()
		return push(b.viewKey(msg).open(r))
	case key.Matches(msg, keys.Sidebar):
		b.focus = paneKinds
	case key.Matches(msg, keys.Filter):
		b.filterOn, m.typing = true, true
		return b.filter.Focus()
	case key.Matches(msg, keys.Describe):
		if r, ok := b.selected(); ok && !r.Missing {
			return push(newDescribe(m, r))
		}
	case key.Matches(msg, keys.Tree):
		if r, ok := b.selected(); ok && hasRelations(r) {
			return push(newTree(r))
		}
	case key.Matches(msg, keys.Copy):
		if r, ok := b.selected(); ok {
			return copyMenu(m, r)
		}
	case key.Matches(msg, keys.Refresh):
		m.sess.Forget()
		clear(b.previews)
		return b.load(m, t)
	}
	return nil
}

// kindView is a screen for one kind of resource, opened by a key on the
// hovered resource – in the list or among the relations.
type kindView struct {
	kind    resource.Kind
	key     key.Binding
	missing bool // also for resources that no longer exist
	open    func(resource.Resource) screen
}

var kindViews = []kindView{
	{kind: resource.KindServer, key: keys.Logs, open: func(r resource.Resource) screen { return newConsole(r) }},
	// Nova keeps the history of deleted servers: who deleted it?
	{kind: resource.KindServer, key: keys.History, missing: true, open: func(r resource.Resource) screen { return newHistory(r) }},
	{kind: resource.KindLoadBalancer, key: keys.Health, open: func(r resource.Resource) screen { return newHealth(r) }},
}

// viewFor is the kind view msg opens on r, if any.
func viewFor(msg tea.KeyPressMsg, r resource.Resource) *kindView {
	for i, v := range kindViews {
		if v.kind == r.Kind && (v.missing || !r.Missing) && key.Matches(msg, v.key) {
			return &kindViews[i]
		}
	}
	return nil
}

func (b *browse) viewKey(msg tea.KeyPressMsg) *kindView {
	r, ok := b.selected()
	if !ok {
		return nil
	}
	return viewFor(msg, r)
}

func canDelete(r resource.Resource) bool {
	sp := resource.SpecFor(r.Kind)
	if sp == nil || r.Missing {
		return false
	}
	_, ok := sp.Action("delete", r)
	return ok
}

// resourceKeys are the keys that do something for r: its kind's views, then
// actions, describe, delete and the tree – only those that apply.
func resourceKeys(r resource.Resource) []key.Binding {
	var ks []key.Binding
	for _, v := range kindViews {
		if v.kind == r.Kind && (v.missing || !r.Missing) {
			ks = append(ks, v.key)
		}
	}
	if r.Missing {
		return append(ks, keys.Copy)
	}
	if sp := resource.SpecFor(r.Kind); sp != nil && len(sp.ActionsFor(r)) > 0 {
		ks = append(ks, keys.Actions)
	}
	ks = append(ks, keys.Describe)
	if canDelete(r) {
		ks = append(ks, keys.Delete)
	}
	if hasRelations(r) {
		ks = append(ks, keys.Tree)
	}
	return append(ks, keys.Copy)
}

// relTarget is the highlighted related resource, or the subject itself
// while a heading is highlighted.
func (b *browse) relTarget() (resource.Resource, bool) {
	entries := b.relEntries()
	if b.relCur < len(entries) && entries[b.relCur].item != nil {
		return *entries[b.relCur].item, true
	}
	return b.subject()
}

func (b *browse) relationsKey(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	entries := b.relEntries()
	var cur *relEntry
	if b.relCur < len(entries) {
		cur = &entries[b.relCur]
	}
	subject, _ := b.subject()
	target := subject
	if cur != nil && cur.item != nil {
		target = *cur.item
	}
	switch {
	case viewFor(msg, target) != nil:
		return push(viewFor(msg, target).open(target))
	case key.Matches(msg, keys.Up):
		b.relCur = max(0, b.relCur-1)
	case key.Matches(msg, keys.Down):
		b.relCur = max(0, min(len(entries)-1, b.relCur+1))
	case key.Matches(msg, keys.Follow) && cur != nil && cur.item == nil:
		return b.loadLazy(m, subject, cur.edge)
	case key.Matches(msg, keys.Follow) && cur != nil:
		return b.jump(m, *cur.item)
	case key.Matches(msg, keys.Back):
		if len(b.history) > 0 {
			return b.back(m)
		}
		b.focus = paneList
	case key.Matches(msg, keys.Close):
		b.focus = paneList
	case key.Matches(msg, keys.Actions) && !target.Missing:
		return m.actionMenu([]resource.Resource{target})
	case key.Matches(msg, keys.Delete) && !target.Missing:
		return m.deleteFlow([]resource.Resource{target})
	case key.Matches(msg, keys.Describe) && !target.Missing:
		return push(newDescribe(m, target))
	case key.Matches(msg, keys.Tree) && hasRelations(target):
		return push(newTree(target))
	case key.Matches(msg, keys.Copy):
		return copyMenu(m, target)
	}
	return nil
}

// --- jumps --------------------------------------------------------------------------------

// groupOf returns the sidebar group a nav entry belongs to.
func (b *browse) groupOf(i int) string {
	for ; i >= 0; i-- {
		if b.nav[i].tab == nil {
			return b.nav[i].group
		}
	}
	return ""
}

// jump moves to a related resource in its own list: the sidebar selects its
// kind, the list selects it and its relations open. esc returns.
func (b *browse) jump(m *Model, it resource.Resource) tea.Cmd {
	if it.Missing {
		return m.notify(toastWarn, kindLabel(it.Kind)+" "+resource.Short(it.ID)+"… does not exist (dangling reference)")
	}
	// A resource already on the path: go back to it instead of going round
	// in circles (router → subnet → router …).
	if i := b.onPath(it.Ref()); i >= 0 {
		b.history = b.history[:i+1]
		return b.back(m)
	}
	if cur, ok := b.selected(); ok {
		b.history = append(b.history, jumpEntry{tab: b.tab(), group: b.groupOf(b.sel), ref: cur.Ref(), label: label(cur), focus: b.focus})
		if len(b.history) > 50 {
			b.history = b.history[1:]
		}
	}
	b.filter.SetValue("")
	home := slices.IndexFunc(b.nav, func(n navItem) bool {
		return n.tab != nil && n.tab.kind == it.Kind && !strings.HasPrefix(n.tab.id, "item:")
	})
	sp := resource.SpecFor(it.Kind)
	var cmds []tea.Cmd
	switch {
	case home >= 0:
		cmds = append(cmds, b.selectNav(m, home))
	case sp != nil && sp.List != nil:
		cmds = append(cmds, b.openTemp(m, "More", kindTab(sp)))
	default: // e.g. pool members: there is no list to jump to
		return b.openItem(m, it)
	}
	b.pending = &it
	return tea.Batch(append(cmds, b.resolvePending(m))...)
}

// resolvePending selects the jump target once its list is loaded. A
// resource that is not in its list (another project, say) gets a list of
// its own.
func (b *browse) resolvePending(m *Model) tea.Cmd {
	t := b.tab()
	if b.pending == nil || t.loaded.IsZero() {
		return nil
	}
	it := *b.pending
	b.pending = nil
	b.landed = it.Ref()
	if i := slices.IndexFunc(t.rows, func(r resource.Resource) bool { return r.Ref() == it.Ref() }); i >= 0 {
		t.cursor = i
		return b.focusOn(m, t.rows[i])
	}
	return b.openItem(m, it)
}

func (b *browse) openItem(m *Model, it resource.Resource) tea.Cmd {
	sp := resource.SpecFor(it.Kind)
	t := &tab{id: "item:" + string(it.Kind) + ":" + it.ID, title: label(it), kind: it.Kind,
		rows: []resource.Resource{it}, loaded: time.Now(),
		load: func(ctx context.Context, s *cloud.Session) ([]resource.Resource, error) {
			r, err := sp.Get(ctx, s, it.Ref())
			return []resource.Resource{r}, err
		}}
	cmd := b.openTemp(m, "More", t)
	b.landed = it.Ref()
	return tea.Batch(cmd, b.focusOn(m, it))
}

// focusOn opens the relations of the selected row when it has any.
func (b *browse) focusOn(m *Model, r resource.Resource) tea.Cmd {
	b.focus = paneList
	if !hasRelations(r) {
		return nil
	}
	b.focus, b.relCur = paneRelations, 0
	return b.ensurePreview(m, r)
}

// onPath is the index of ref in the jump path, or -1.
func (b *browse) onPath(ref resource.Ref) int {
	for i := len(b.history) - 1; i >= 0; i-- {
		if b.history[i].ref == ref {
			return i
		}
	}
	return -1
}

// startScans runs the scans once every other sidebar list has loaded (or
// failed): they then reuse those lists instead of fetching them again.
func (b *browse) startScans(m *Model) tea.Cmd {
	if b.scansStarted {
		return nil
	}
	for _, n := range b.nav {
		if t := n.tab; t != nil && !t.lazy && !strings.HasPrefix(t.id, "item:") && t.loaded.IsZero() && t.err == nil {
			return nil // still waiting for this one
		}
	}
	b.scansStarted = true
	var cmds []tea.Cmd
	for _, n := range b.nav {
		if t := n.tab; t != nil && t.lazy && t.loaded.IsZero() && !t.loading {
			cmds = append(cmds, b.load(m, t))
		}
	}
	return tea.Batch(cmds...)
}

// ensureScan starts a lazy list when you move into it before startScans
// got to it.
func (b *browse) ensureScan(m *Model) tea.Cmd {
	t := b.tab()
	if !t.lazy || b.focus == paneKinds || !t.loaded.IsZero() || t.loading || t.err != nil {
		return nil
	}
	return b.load(m, t)
}

// collapse forgets the jump path once you select something else yourself –
// another row, another kind: the path only explains how you got to the
// selected resource. ← and → on the same resource keep it.
func (b *browse) collapse() {
	if len(b.history) == 0 || b.pending != nil {
		return
	}
	if r, ok := b.selected(); !ok || r.Ref() != b.landed {
		b.history = nil
	}
}

// back returns to where the last jump came from.
func (b *browse) back(m *Model) tea.Cmd {
	n := len(b.history)
	if n == 0 {
		return nil
	}
	e := b.history[n-1]
	b.history, b.pending = b.history[:n-1], nil
	i := slices.IndexFunc(b.nav, func(x navItem) bool { return x.tab == e.tab })
	if i < 0 { // a temporary list was replaced in the meantime: bring it back
		b.openTemp(m, e.group, e.tab)
		i = b.sel
	}
	b.sel = i
	b.filter.SetValue("")
	t := b.tab()
	if j := slices.IndexFunc(t.rows, func(r resource.Resource) bool { return r.Ref() == e.ref }); j >= 0 {
		t.cursor = j
	}
	b.landed = e.ref
	if r, ok := b.selected(); ok && e.focus == paneRelations {
		return b.focusOn(m, r)
	}
	b.focus = e.focus
	return nil
}

// --- palette ------------------------------------------------------------------------------

func (b *browse) paletteEntries() []paletteEntry {
	q := strings.ToLower(strings.TrimSpace(b.palette.Value()))
	var out []paletteEntry
	group := ""
	for i, n := range b.nav {
		t := n.tab
		if t == nil {
			group = n.group
			continue
		}
		if group == "Search" || group == "More" {
			continue // temporary lists are offered again below
		}
		names := []string{strings.ToLower(t.title), t.id}
		if sp := resource.SpecFor(t.kind); sp != nil {
			names = append(append(names, string(sp.Kind)), sp.Aliases...)
		}
		if q != "" && !slices.ContainsFunc(names, func(n string) bool { return strings.HasPrefix(n, q) }) {
			continue
		}
		out = append(out, paletteEntry{label: t.title, hint: group, open: func(b *browse, m *Model) tea.Cmd {
			b.focus = paneList
			return b.selectNav(m, i)
		}})
	}
	for _, sp := range resource.All() {
		if sp.List == nil || slices.ContainsFunc(b.nav, func(n navItem) bool { return n.tab != nil && n.tab.kind == sp.Kind }) {
			continue
		}
		names := append([]string{sp.Plural, string(sp.Kind), strings.ToLower(kindTitles[sp.Kind])}, sp.Aliases...)
		if q != "" && !slices.ContainsFunc(names, func(n string) bool { return strings.HasPrefix(n, q) }) {
			continue
		}
		t := kindTab(sp)
		out = append(out, paletteEntry{label: t.title, hint: "More", open: func(b *browse, m *Model) tea.Cmd {
			return b.openTemp(m, "More", t)
		}})
	}
	if q != "" {
		find := paletteEntry{label: "Find “" + b.palette.Value() + "”", hint: "IP, ID, MAC or text across everything", open: func(b *browse, m *Model) tea.Cmd {
			return b.openFind(m, strings.TrimSpace(b.palette.Value()))
		}}
		if resource.LooksLikeID(q) || len(out) == 0 {
			out = append([]paletteEntry{find}, out...)
		} else {
			out = append(out, find)
		}
	}
	return out
}

// openFind adds the results as a "Search" list in the sidebar.
func (b *browse) openFind(m *Model, q string) tea.Cmd {
	return b.openTemp(m, "Search", &tab{id: "find:" + q, title: q, note: "MATCH",
		load: func(ctx context.Context, s *cloud.Session) ([]resource.Resource, error) {
			return resource.Find(ctx, s, q)
		}})
}

// openTemp shows a list that is not pinned in the sidebar (search results,
// rarely used kinds) at the end of it, replacing the previous one of its group.
func (b *browse) openTemp(m *Model, group string, t *tab) tea.Cmd {
	cur := b.tab()
	inGroup := false
	b.nav = slices.DeleteFunc(b.nav, func(n navItem) bool {
		if n.tab == nil {
			inGroup = n.group == group
		}
		return inGroup
	})
	b.nav = append(b.nav, navItem{group: group}, navItem{tab: t})
	b.focus = paneList
	if i := slices.IndexFunc(b.nav, func(n navItem) bool { return n.tab == cur }); i >= 0 {
		b.sel = i // keep the selection valid while the list changes
	}
	return b.selectNav(m, len(b.nav)-1)
}

func (b *browse) paletteKey(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	entries := b.paletteEntries()
	switch msg.String() {
	case "esc":
		b.palOn, m.typing = false, false
		b.palette.Blur()
		return nil
	case "up", "ctrl+p":
		b.palIdx = max(0, b.palIdx-1)
		return nil
	case "down", "ctrl+n", "tab":
		b.palIdx = min(len(entries)-1, b.palIdx+1)
		return nil
	case "enter":
		b.palOn, m.typing = false, false
		b.palette.Blur()
		if b.palIdx < len(entries) {
			return entries[b.palIdx].open(b, m)
		}
		return nil
	}
	var cmd tea.Cmd
	b.palette, cmd = b.palette.Update(msg)
	b.palIdx = 0
	return cmd
}

// copyID puts a resource ID on the clipboard (OSC 52, works over SSH too).
func copyID(m *Model, r resource.Resource) tea.Cmd {
	return copyText(m, r.ID, "ID of "+kindLabel(r.Kind)+" "+label(r))
}

func copyText(m *Model, text, what string) tea.Cmd {
	return tea.Batch(tea.SetClipboard(text), m.notify(toastOK, "Copied "+what))
}

// copyMenu offers what to copy: the ID (enter), the name, the addresses in
// the resource's columns, or the whole resource as YAML. With nothing but an
// ID it copies right away.
func copyMenu(m *Model, r resource.Resource) tea.Cmd {
	what := kindLabel(r.Kind) + " " + label(r)
	items := []menuItem{{label: "ID", note: r.ID, key: 'i', run: func() tea.Cmd { return copyID(m, r) }}}
	if r.Name != "" && r.Name != r.ID {
		items = append(items, menuItem{label: "name", note: r.Name, key: 'n', run: func() tea.Cmd {
			return copyText(m, r.Name, "name of "+what)
		}})
	}
	if ips := addresses(r); len(ips) > 0 {
		joined := strings.Join(ips, " ")
		label := "address"
		if len(ips) > 1 {
			label = "addresses"
		}
		items = append(items, menuItem{label: label, note: joined, key: 'a', run: func() tea.Cmd {
			return copyText(m, joined, label+" of "+what)
		}})
	}
	if r.Raw != nil && !r.Missing {
		items = append(items, menuItem{label: "as YAML", note: "everything describe shows", key: 'y', run: func() tea.Cmd {
			return copyText(m, toYAML(r.Raw), what+" as YAML")
		}})
	}
	if len(items) == 1 {
		return items[0].run()
	}
	return m.open(&menuModal{title: "copy · " + what, items: items})
}

// addresses are the IP addresses and CIDRs in a resource's columns.
func addresses(r resource.Resource) []string {
	var out []string
	fields := strings.FieldsFunc(strings.Join(append(slices.Clone(r.Cells), r.Info), " "), func(c rune) bool {
		return !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' || c == '.' || c == ':' || c == '/')
	})
	for _, f := range fields {
		_, _, cidrErr := net.ParseCIDR(f)
		if (net.ParseIP(f) != nil || cidrErr == nil) && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

// --- view -----------------------------------------------------------------------------------

const kindsWidth = 26

func (b *browse) view(m *Model, w, h int) []string {
	if len(b.history) > 0 { // how deep you are: the full jump path
		return append([]string{b.pathLine(m, w)}, b.columns(m, w, h-1)...)
	}
	return b.columns(m, w, h)
}

// pathLine shows every step of the jump path, e.g.
// "server web-1 › volume data-1 › snapshot data-1-nightly".
func (b *browse) pathLine(m *Model, w int) string {
	th := m.th
	var steps []string
	for _, e := range b.history {
		steps = append(steps, th.fg(th.kindColor(e.tab.kind)).Render(kindLabel(e.ref.Kind)+" ")+th.fg(th.text).Render(e.label))
	}
	if r, ok := b.selected(); ok {
		steps = append(steps, th.fg(th.kindColor(r.Kind)).Render(kindLabel(r.Kind)+" ")+th.fg(th.accent).Bold(true).Render(label(r)))
	}
	sep := th.fg(th.faint).Render(" › ")
	lead := " " + th.fg(th.muted).Render(fmt.Sprintf("depth %d  ", len(steps)))
	for len(steps) > 2 && ansi.StringWidth(lead+strings.Join(steps, sep)) > w-2 {
		steps = append(steps[:1], steps[2:]...) // drop from the middle, keep start and end
		steps[1] = th.fg(th.faint).Render("…") + sep + steps[1]
	}
	return ansi.Truncate(lead+strings.Join(steps, sep), w, "…")
}

func (b *browse) columns(m *Model, w, h int) []string {
	// The relations column only appears when you move into it (→); then
	// as many columns as fit stay visible, ending with the focused one.
	var panes []int
	switch {
	case b.focus == paneRelations && w >= 150:
		panes = []int{paneKinds, paneList, paneRelations}
	case b.focus == paneRelations && w >= 90:
		panes = []int{paneList, paneRelations}
	case w >= 90:
		panes = []int{paneKinds, paneList}
	default:
		panes = []int{b.focus}
	}
	n := len(panes)
	widths := map[int]int{}
	rest := w - (len(panes) - 1)
	for _, p := range panes {
		switch {
		case p == paneKinds && n > 1:
			widths[p] = kindsWidth
		case p == paneRelations && n > 1:
			widths[p] = max(44, w*36/100)
		}
		rest -= widths[p]
	}
	for _, p := range panes {
		if widths[p] == 0 {
			widths[p] = rest
		}
	}

	cols := make([][]string, 0, len(panes))
	for _, p := range panes {
		var lines []string
		switch p {
		case paneKinds:
			lines = b.kindsPane(m, widths[p], h)
		case paneList:
			lines = b.listPane(m, widths[p], h)
		case paneRelations:
			lines = b.relationsPane(m, widths[p], h)
		}
		cols = append(cols, fill(lines, h))
	}
	out := make([]string, h)
	for i := range out {
		var parts []string
		for c, p := range panes {
			parts = append(parts, padRight(cols[c][i], widths[p]))
		}
		out[i] = strings.Join(parts, " ")
	}
	if b.proj.on {
		box := b.projectBox(m, min(80, w-4), min(16, h))
		x := max(0, (w-ansi.StringWidth(box[0]))/2)
		for i, l := range box {
			if i+1 < len(out) {
				out[i+1] = overlayAt(out[i+1], l, x)
			}
		}
	}
	if b.palOn {
		box := b.paletteBox(m, min(72, w-4), min(14, h))
		x := max(0, (w-ansi.StringWidth(box[0]))/2)
		for i, l := range box {
			if i+1 < len(out) {
				out[i+1] = overlayAt(out[i+1], l, x)
			}
		}
	}
	return out
}

// overlayAt draws over onto base starting at column x.
func overlayAt(base, over string, x int) string {
	ow := ansi.StringWidth(over)
	left := padRight(ansi.Truncate(base, x, ""), x)
	return left + "\x1b[0m" + over + "\x1b[0m" + ansi.TruncateLeft(base, x+ow, "")
}

// kindsPane is the sidebar: every list grouped by service, with counts and
// a dot when something in it needs attention.
func (b *browse) kindsPane(m *Model, w, h int) []string {
	th := m.th
	focused := b.focus == paneKinds
	var lines []string
	selLine := 0
	for i, n := range b.nav {
		if n.tab == nil {
			if i > 0 {
				lines = append(lines, "")
			}
			lines = append(lines, " "+th.fg(th.muted).Bold(true).Render(strings.ToUpper(n.group)))
			continue
		}
		t, sel := n.tab, i == b.sel
		var l line
		var bg color.Color
		switch {
		case sel && focused:
			l.add("▌ ", th.fg(th.accent))
			bg = th.selBG
		case sel:
			l.add("▌ ", th.fg(th.border))
		default:
			l.add("  ", lipgloss.NewStyle())
		}
		st := th.fg(th.text)
		if sel {
			st = st.Bold(true)
		}
		count, dot := b.navBadge(m, t)
		l.add(padRight(ansi.Truncate(t.title, w-10, "…"), w-ansi.StringWidth(count)-6), st)
		l.add(count, th.fg(th.accent))
		l.add(" ", lipgloss.NewStyle())
		l.addSeg(dot)
		if sel {
			selLine = len(lines)
		}
		lines = append(lines, l.render(w-2, bg))
	}
	// Keep the selection in view and draw the column's right edge.
	off := max(0, min(selLine-h/2, len(lines)-h))
	lines = fill(lines[off:], h)
	for i := range lines {
		lines[i] = padRight(lines[i], w-1) + th.fg(th.faint).Render("│")
	}
	return lines
}

// navBadge is the count and a health dot for a sidebar entry.
func (b *browse) navBadge(m *Model, t *tab) (string, seg) {
	th := m.th
	switch {
	case t.loading && t.loaded.IsZero():
		return "", seg{m.spin.View(), lipgloss.NewStyle()}
	case t.err != nil:
		return "", seg{"✕", th.fg(th.bad)}
	case t.loaded.IsZero() && t.lazy && !t.loading:
		return "–", seg{" ", lipgloss.NewStyle()} // not scanned yet
	case t.loaded.IsZero():
		return "", seg{" ", lipgloss.NewStyle()}
	}
	count := strconv.Itoa(len(t.rows))
	if t.id == "orphans" || t.id == "consistency" {
		if len(t.rows) > 0 {
			return count, seg{"●", th.fg(th.warn)}
		}
		return count, seg{" ", lipgloss.NewStyle()}
	}
	worst := resource.ClassOK
	for _, r := range t.rows {
		switch c := resource.Classify(r.Status); {
		case c == resource.ClassBad:
			worst = c
		case c == resource.ClassPending && worst != resource.ClassBad, c == resource.ClassWarn && worst == resource.ClassOK:
			worst = c
		}
	}
	switch worst {
	case resource.ClassBad:
		return count, seg{"●", th.fg(th.bad)}
	case resource.ClassPending:
		return count, seg{"●", th.fg(th.pending)}
	case resource.ClassWarn:
		return count, seg{"●", th.fg(th.warn)}
	}
	return count, seg{" ", lipgloss.NewStyle()}
}

// listPane is the middle column: the resources of the selected list.
func (b *browse) listPane(m *Model, w, h int) []string {
	th := m.th
	t := b.tab()
	focused := b.focus == paneList
	titleStyle := th.fg(th.text).Bold(true)
	if focused {
		titleStyle = th.fg(th.accent).Bold(true)
	}
	title := " " + titleStyle.Render(t.title)
	if !t.loaded.IsZero() {
		title += "  " + th.fg(th.accent).Render(strconv.Itoa(len(t.rows)))
	}
	if n := len(t.marks); n > 0 {
		title += "  " + lipgloss.NewStyle().Foreground(th.onAccent).Background(th.accent2).Bold(true).Render(fmt.Sprintf(" %d marked ", n))
	}
	var status string
	switch {
	case t.loading && !t.loaded.IsZero():
		status = m.spin.View() + " refreshing"
	case !t.loaded.IsZero():
		status = "updated " + resource.Age(t.loaded) + " ago"
	}
	status = th.fg(th.muted).Render(status) + " "
	gap := max(1, w-ansi.StringWidth(title)-ansi.StringWidth(status))
	out := []string{title + strings.Repeat(" ", gap) + status, ""}
	out = append(out, b.table(m, t, w, h-len(out)-1, focused)...)
	return append(out, b.footer(m, t, w))
}

type column struct {
	title string
	cell  func(r resource.Resource) string
	max   int
}

// statusColumns are rendered as pills.
var statusColumns = []string{"STATUS", "PROVISIONING", "OPERATING"}

func columns(t *tab) []column {
	var cols []column
	sp := resource.SpecFor(t.kind)
	if sp != nil {
		for i, name := range sp.Columns {
			switch {
			case name == "ID" && i > 0, name == "POWER":
				continue // the details show the ID; the status dot covers power
			case name == "ID" || name == "NAME":
				cols = append(cols, column{title: "NAME", max: 34, cell: label})
				continue
			}
			cols = append(cols, column{title: name, max: 34, cell: func(r resource.Resource) string {
				if i < len(r.Cells) {
					return r.Cells[i]
				}
				return ""
			}})
		}
	} else {
		cols = []column{
			{title: "KIND", max: 12, cell: func(r resource.Resource) string { return kindLabel(r.Kind) }},
			{title: "NAME", max: 34, cell: label},
			{title: t.note, max: 70, cell: func(r resource.Resource) string { return r.Note }},
			{title: "FIX", max: 60, cell: func(r resource.Resource) string { return r.Fix }},
		}
	}
	if t.kind != resource.KindCluster {
		k8s := column{title: "K8S", max: 40, cell: resource.K8sLabel}
		at := min(1, len(cols))
		if sp == nil {
			at = 2
		}
		cols = slices.Insert(cols, at, k8s)
	}
	// Calm tables: drop columns that are empty for every row, and – with a
	// few rows to compare – columns where every row says the same thing.
	return slices.DeleteFunc(cols, func(c column) bool {
		if c.title == "NAME" || len(t.rows) == 0 {
			return false
		}
		first := c.cell(t.rows[0])
		same := !slices.ContainsFunc(t.rows, func(r resource.Resource) bool { return c.cell(r) != first })
		explains := sp == nil && (c.title == t.note || c.title == "FIX") // even when every row says the same
		return first == "" && same || same && len(t.rows) >= 3 && !explains
	})
}

// label names a resource compactly: its name, else what identifies it
// (the IP of a port), else a short ID.
func label(r resource.Resource) string {
	switch {
	case r.Name != "":
		return r.Name
	case r.Info != "" && r.Kind == resource.KindPort:
		return strings.Fields(r.Info)[0]
	}
	return resource.Short(r.ID) + "…"
}

func (b *browse) table(m *Model, t *tab, w, h int, focused bool) []string {
	th := m.th
	rows := b.visible(t)
	if h < 2 {
		return fill(nil, h)
	}
	switch {
	case t.err != nil: // the whole error: it is the only thing this list has to say
		out := []string{"  " + th.fg(th.bad).Bold(true).Render("✕ "+t.title+" could not be loaded"), ""}
		for _, l := range strings.Split(lipgloss.NewStyle().Width(max(20, w-6)).Render(resource.ErrorDetail(t.err)), "\n") {
			out = append(out, "  "+th.fg(th.text).Render(l))
		}
		return fill(append(out, "", "  "+th.fg(th.muted).Render("r tries again")), h)
	case t.loaded.IsZero() && t.lazy && !t.loading:
		out := []string{"  " + th.fg(th.text).Bold(true).Render(t.title) + th.fg(th.muted).Render(" runs once the lists above have loaded"), ""}
		for _, l := range strings.Split(lipgloss.NewStyle().Width(max(20, w-4)).Render(t.about), "\n") {
			out = append(out, "  "+th.fg(th.muted).Render(l))
		}
		out = append(out, "", "  "+th.fg(th.accent).Render("→")+th.fg(th.muted).Render(" run it now"))
		return fill(out, h)
	case t.loaded.IsZero():
		return fill([]string{"  " + m.spin.View() + th.fg(th.muted).Render(" Loading "+strings.ToLower(t.title)+"…")}, h)
	case len(rows) == 0 && b.filter.Value() != "":
		return fill([]string{"  " + th.fg(th.muted).Render("Nothing matches “"+b.filter.Value()+"”.")}, h)
	case len(rows) == 0:
		return fill([]string{"  " + th.fg(th.ok).Render("✓ ") + th.fg(th.muted).Render("Nothing here.")}, h)
	}

	cols := columns(t)
	widths := make([]int, len(cols))
	for i, c := range cols {
		widths[i] = ansi.StringWidth(headerTitle(t, c))
		for _, r := range t.rows {
			cw := min(c.max, ansi.StringWidth(c.cell(r)))
			if slices.Contains(statusColumns, c.title) {
				cw += 2 // pill padding
			}
			widths[i] = max(widths[i], cw)
		}
	}
	// Shrink until the table fits: the widest
	// column of the least important kind gives way first – K8S before
	// details, details before NAME and the reason of mixed lists.
	prio := func(c column) int {
		switch {
		case c.title == "K8S":
			return 0
		case c.title == "NAME", c.title == t.note, slices.Contains(statusColumns, c.title):
			return 2
		}
		return 1
	}
	avail := w - 6 - 2*len(cols) // 6 = selection bar + dot + the › marker
	for sum(widths) > avail && len(cols) > 1 {
		pick := -1
		for p := 0; p <= 2 && pick < 0; p++ {
			for i, c := range cols {
				if prio(c) == p && widths[i] > 10 && (pick < 0 || widths[i] > widths[pick]) {
					pick = i
				}
			}
		}
		if pick < 0 { // nothing left to shrink: drop the last column
			cols, widths = cols[:len(cols)-1], widths[:len(widths)-1]
			avail += 2
			continue
		}
		widths[pick]--
	}

	var hdr line
	hdr.add("    ", lipgloss.NewStyle())
	for i, c := range cols {
		st := th.fg(th.muted).Bold(true)
		if c.title == t.sortCol {
			st = th.fg(th.accent).Bold(true)
		}
		hdr.add(padRight(headerTitle(t, c), widths[i])+"  ", st)
	}
	out := []string{hdr.render(w, nil)}

	body := h - 1
	t.cursor = max(0, min(t.cursor, len(rows)-1))
	if t.cursor < t.offset {
		t.offset = t.cursor
	}
	if t.cursor >= t.offset+body {
		t.offset = t.cursor - body + 1
	}
	t.offset = max(0, min(t.offset, len(rows)-body))
	for i := t.offset; i < min(len(rows), t.offset+body); i++ {
		// The cursor shows only when you are in the list; while the row's
		// relations are open it stays dimly highlighted for context.
		sel := i == t.cursor && (focused || b.focus == paneRelations)
		var bg color.Color
		switch {
		case sel && focused:
			bg = th.selBG
		case sel:
			bg = th.selDim
		}
		r := row(m, rows[i], cols, widths, sel, focused, t.marks[rows[i].Ref()])
		if sel && focused && hasRelations(rows[i]) {
			// › marks that → leads to this row's relations.
			out = append(out, r.render(w-2, bg)+lipgloss.NewStyle().Foreground(th.accent).Background(bg).Bold(true).Render("› "))
			continue
		}
		out = append(out, r.render(w, bg))
	}
	return fill(out, h)
}

func row(m *Model, r resource.Resource, cols []column, widths []int, sel, focused, marked bool) line {
	th := m.th
	var l line
	switch {
	case sel && focused:
		l.add("▌ ", th.fg(th.accent).Bold(true))
	case sel:
		l.add("▌ ", th.fg(th.border))
	default:
		l.add("  ", lipgloss.NewStyle())
	}
	if marked {
		l.add("✓ ", th.fg(th.accent2).Bold(true))
	} else {
		c, dot := th.status(r.Status)
		l.add(dot+" ", th.fg(c))
	}
	for j, col := range cols {
		text := ansi.Truncate(col.cell(r), widths[j], "…")
		switch {
		case slices.Contains(statusColumns, col.title) && text != "":
			status := text
			if col.title == "STATUS" {
				status = r.Status // e.g. "detaching (2h)" is coloured as detaching
			}
			p := th.pill(ansi.Truncate(text, widths[j]-2, "…"))
			pc, _ := th.status(status)
			p.style = p.style.Foreground(pc)
			l.addSeg(p)
			l.add(strings.Repeat(" ", max(0, widths[j]-ansi.StringWidth(p.text)))+"  ", lipgloss.NewStyle())
			continue
		case col.title == "NAME":
			st := th.fg(th.text)
			switch {
			case sel && focused:
				st = th.fg(th.accent).Bold(true)
			case marked:
				st = th.fg(th.accent2)
			case sel:
				st = st.Bold(true)
			}
			l.add(padRight(text, widths[j])+"  ", st)
			continue
		case col.title == "KIND":
			l.add(padRight(text, widths[j])+"  ", th.fg(th.kindColor(r.Kind)))
			continue
		case col.title == "K8S":
			l.add(padRight(text, widths[j])+"  ", th.fg(th.k8s))
			continue
		}
		st := th.fg(th.muted)
		if sel && focused {
			st = th.fg(th.text)
		}
		l.add(padRight(text, widths[j])+"  ", st)
	}
	return l
}

func sum(xs []int) int {
	s := 0
	for _, x := range xs {
		s += x
	}
	return s
}

func padRight(s string, w int) string {
	if d := w - ansi.StringWidth(s); d > 0 {
		return s + strings.Repeat(" ", d)
	}
	return s
}

// statusBar summarises the visible rows: a thin bar split by status class
// plus a legend, e.g. "━━━━━━━━━━━━ 3 ok · 1 off".
func statusBar(m *Model, rows []resource.Resource) string {
	th := m.th
	classes := []struct {
		class resource.StatusClass
		name  string
		color color.Color
	}{
		{resource.ClassOK, "ok", th.ok}, {resource.ClassPending, "busy", th.pending}, {resource.ClassWarn, "degraded", th.warn},
		{resource.ClassBad, "error", th.bad}, {resource.ClassInactive, "off", th.inactive},
	}
	counts := map[resource.StatusClass]int{}
	for _, r := range rows {
		counts[resource.Classify(r.Status)]++
	}
	if len(rows) == 0 {
		return ""
	}
	const width = 12
	var bar, legend strings.Builder
	used := 0
	for i, c := range classes {
		n := counts[c.class]
		if n == 0 {
			continue
		}
		cells := max(1, n*width/len(rows))
		if i == len(classes)-1 || used+cells > width {
			cells = max(1, width-used)
		}
		used += cells
		bar.WriteString(th.fg(c.color).Render(strings.Repeat("━", cells)))
		if legend.Len() > 0 {
			legend.WriteString(th.fg(th.faint).Render(" · "))
		}
		legend.WriteString(th.fg(c.color).Render(strconv.Itoa(n)) + th.fg(th.muted).Render(" "+c.name))
	}
	return bar.String() + "  " + legend.String()
}

func (b *browse) footer(m *Model, t *tab, w int) string {
	th := m.th
	rows := b.visible(t)
	switch {
	case b.filterOn:
		return " " + b.filter.View()
	case b.filter.Value() != "":
		return " " + th.fg(th.muted).Render(fmt.Sprintf("%d of %d · filter ", len(rows), len(t.rows))) +
			th.fg(th.accent).Render(b.filter.Value()) + th.fg(th.muted).Render("  esc clears")
	case !t.loaded.IsZero():
		return ansi.Truncate("  "+statusBar(m, rows), w, "…")
	}
	return ""
}

// relationsPane is the right column: the subject (selected row or a
// resource followed from it) and everything it is connected to.
func (b *browse) relationsPane(m *Model, w, h int) []string {
	th := m.th
	focused := b.focus == paneRelations
	r, ok := b.subject()
	if !ok {
		return th.box("relations", nil, w, h, false)
	}

	names := []string{label(r)} // the full path is shown above the columns
	title := strings.Join(names, " › ")
	for len(names) > 1 && ansi.StringWidth(title) > w-8 {
		names = names[1:]
		title = "… › " + strings.Join(names, " › ")
	}

	var body []line
	var head line
	head.addSeg(th.pill(r.Status))
	head.add("  "+kindLabel(r.Kind), th.fg(th.kindColor(r.Kind)))
	body = append(body, head)
	var id line
	id.add(r.ID, th.fg(th.muted))
	body = append(body, id)
	if r.Info != "" {
		var info line
		info.add(r.Info, th.fg(th.muted))
		body = append(body, info)
	}
	if k := resource.K8sLabel(r); k != "" {
		var l line
		l.add("⎈ "+k, th.fg(th.k8s))
		body = append(body, l)
	}
	body = append(body, nil)

	p := b.previews[r.Ref()]
	switch {
	case !hasRelations(r):
		var l line
		l.add("no relations", th.fg(th.muted))
		body = append(body, l)
	case p == nil || p.loading:
		var l line
		l.add(m.spin.View()+" ", lipgloss.NewStyle())
		l.add("resolving relations…", th.fg(th.muted))
		body = append(body, l)
	case len(p.edges) == 0:
		var l line
		l.add("nothing related", th.fg(th.muted))
		body = append(body, l)
	default:
		body = append(body, b.relLines(m, p, w-4, h-2-len(body), focused)...)
	}
	return th.box(title, body, w, h, focused)
}

// relLines lists relations as headings with their items; the selected
// entry is highlighted and kept in view.
func (b *browse) relLines(m *Model, p *preview, w, room int, focused bool) []line {
	th := m.th
	entries := b.relEntries()
	b.relCur = max(0, min(b.relCur, len(entries)-1))
	var lines []line
	var marked []bool
	selLine, idx := 0, 0
	add := func(l line, sel bool) {
		lines, marked = append(lines, l), append(marked, sel)
	}
	for _, e := range p.edges {
		var hl line
		hl.add(e.name, th.fg(th.accent).Bold(true))
		switch {
		case e.err != nil && resource.IsForbidden(e.err):
			hl.add("  forbidden – admin only?", th.fg(th.bad))
		case e.err != nil:
			hl.add("  "+resource.ShortError(e.err), th.fg(th.bad))
		case e.loaded:
			hl.add("  "+strconv.Itoa(len(e.items)), th.fg(th.muted))
		}
		add(hl, false)
		entry := func(l line) {
			sel := focused && idx == b.relCur
			lead := seg{"  ", lipgloss.NewStyle()}
			if sel {
				selLine = len(lines)
				lead = seg{"▌ ", th.fg(th.accent)}
			}
			add(append(line{lead}, l...), sel)
			idx++
		}
		if e.lazy && !e.loaded {
			var l line
			if e.loading {
				l.add(m.spin.View()+" searching…", th.fg(th.muted))
			} else {
				l.add("→ search", th.fg(th.muted))
			}
			entry(l)
			continue
		}
		for _, it := range e.items {
			var l line
			ic, idot := th.status(it.Status)
			name := label(it)
			if it.Missing {
				ic, idot, name = th.bad, "✕", resource.Short(it.ID)+"… not found"
			}
			l.add(idot+" ", th.fg(ic))
			if b.onPath(it.Ref()) >= 0 { // where you came from: → goes back there
				l.add(name, th.fg(th.muted).Bold(focused && idx == b.relCur))
				l.add("  ↩ back", th.fg(th.faint))
				entry(l)
				continue
			}
			l.add(name, th.fg(th.text).Bold(focused && idx == b.relCur))
			if k := resource.K8sLabel(it); k != "" && w > 50 {
				l.add("  ⎈ "+k, th.fg(th.k8s))
			}
			entry(l)
		}
	}
	off := 0
	if room > 0 && selLine >= room {
		off = selLine - room + 1
	}
	var out []line
	for i := off; i < len(lines) && len(out) < room; i++ {
		l := lines[i]
		if marked[i] { // highlight the selected entry across the panel
			var hl line
			for _, s := range l {
				if _, unset := s.style.GetBackground().(lipgloss.NoColor); unset {
					s.style = s.style.Background(th.selBG)
				}
				hl = append(hl, s)
			}
			hl.add(strings.Repeat(" ", max(0, w-lineWidth(l))), lipgloss.NewStyle().Background(th.selBG))
			l = hl
		}
		out = append(out, l)
	}
	return out
}

func lineWidth(l line) int {
	n := 0
	for _, s := range l {
		n += ansi.StringWidth(s.text)
	}
	return n
}

func (b *browse) paletteBox(m *Model, w, h int) []string {
	th := m.th
	var input line
	input.add("› ", th.fg(th.accent).Bold(true))
	if v := b.palette.Value(); v != "" {
		input.add(v, th.fg(th.text))
		input.add("▌", th.fg(th.accent))
	} else {
		input.add("▌", th.fg(th.accent))
		input.add(b.palette.Placeholder, th.fg(th.muted))
	}
	body := []line{input, nil}
	for i, e := range b.paletteEntries() {
		if len(body) >= h-2 {
			break
		}
		var l line
		if i == b.palIdx {
			l.add("▌ ", th.fg(th.accent))
			l.add(padRight(e.label, 22), th.fg(th.text).Bold(true))
		} else {
			l.add("  ", lipgloss.NewStyle())
			l.add(padRight(e.label, 22), th.fg(th.text))
		}
		l.add(e.hint, th.fg(th.muted))
		body = append(body, l)
	}
	return th.box("go to", body, w, min(h, max(len(body)+2, 6)), true)
}

// --- projects -----------------------------------------------------------------------------

func (b *browse) openProjects(m *Model) tea.Cmd {
	b.proj.on, m.typing, b.proj.idx = true, true, 0
	b.proj.input.SetValue("")
	cmds := []tea.Cmd{b.proj.input.Focus()}
	if b.proj.rows == nil && !b.proj.loading {
		b.proj.loading = true
		sess := m.sess
		cmds = append(cmds, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			rows, err := resource.Projects(ctx, sess)
			return projectsMsg{rows, err}
		})
	}
	return tea.Batch(cmds...)
}

// projectMatches filters projects by name, ID or description.
func (b *browse) projectMatches() []resource.Resource {
	q := strings.ToLower(strings.TrimSpace(b.proj.input.Value()))
	var out []resource.Resource
	for _, p := range b.proj.rows {
		if q == "" || strings.Contains(strings.ToLower(p.Name+" "+p.ID+" "+p.Info), q) {
			out = append(out, p)
		}
	}
	return out
}

func (b *browse) projectKey(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	matches := b.projectMatches()
	switch msg.String() {
	case "esc":
		b.proj.on, m.typing = false, false
		b.proj.input.Blur()
		return nil
	case "up", "ctrl+p":
		b.proj.idx = max(0, b.proj.idx-1)
		return nil
	case "down", "ctrl+n", "tab":
		b.proj.idx = max(0, min(len(matches)-1, b.proj.idx+1))
		return nil
	case "enter":
		if b.proj.idx >= len(matches) {
			return nil
		}
		b.proj.on, m.typing = false, false
		b.proj.input.Blur()
		return m.switchProject(matches[b.proj.idx])
	}
	var cmd tea.Cmd
	b.proj.input, cmd = b.proj.input.Update(msg)
	b.proj.idx = 0
	return cmd
}

func (b *browse) projectBox(m *Model, w, h int) []string {
	th := m.th
	var input line
	input.add("› ", th.fg(th.accent).Bold(true))
	if v := b.proj.input.Value(); v != "" {
		input.add(v, th.fg(th.text))
		input.add("▌", th.fg(th.accent))
	} else {
		input.add("▌", th.fg(th.accent))
		input.add(b.proj.input.Placeholder, th.fg(th.muted))
	}
	body := []line{input, nil}
	matches := b.projectMatches()
	switch {
	case b.proj.loading:
		var l line
		l.add(m.spin.View()+" loading projects…", th.fg(th.muted))
		body = append(body, l)
	case b.proj.err != nil:
		var l line
		l.add(resource.ShortError(b.proj.err), th.fg(th.bad))
		body = append(body, l)
	case len(matches) == 0:
		var l line
		l.add("no project matches", th.fg(th.muted))
		body = append(body, l)
	}
	room := h - 2 - len(body)
	start := max(0, min(b.proj.idx-room+1, len(matches)-room))
	for i := start; i < len(matches) && len(body) < h-2; i++ {
		p := matches[i]
		var l line
		lead, st := seg{"  ", lipgloss.NewStyle()}, th.fg(th.text)
		if i == b.proj.idx {
			lead, st = seg{"▌ ", th.fg(th.accent)}, st.Bold(true)
		}
		l.addSeg(lead)
		l.add(padRight(ansi.Truncate(p.Name, 30, "…"), 31), st)
		if p.ID == m.sess.ProjectID {
			l.add("● current  ", th.fg(th.ok))
		}
		l.add(resource.Short(p.ID)+"…  "+p.Info, th.fg(th.muted))
		body = append(body, l)
	}
	title := "switch project"
	if n := len(b.proj.rows); n > 0 {
		title += fmt.Sprintf(" (%d)", n)
	}
	return th.box(title, body, w, min(h, max(len(body)+2, 6)), true)
}

// targets are the marked rows of the current list, or the selected row.
func (b *browse) targets() []resource.Resource {
	t := b.tab()
	var out []resource.Resource
	for _, r := range b.visible(t) {
		if t.marks[r.Ref()] {
			out = append(out, r)
		}
	}
	if len(out) == 0 {
		if r, ok := b.selected(); ok {
			out = append(out, r)
		}
	}
	return out
}
