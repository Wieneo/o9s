package tui

import (
	"context"
	"fmt"
	"image/color"
	"maps"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/Wieneo/o9s/internal/resource"
)

// tnode is a resource or a relation group ("Amphorae") in the tree.
type tnode struct {
	res     *resource.Resource
	edge    *resource.Edge
	owner   resource.Resource
	parent  *tnode
	kids    []*tnode
	path    map[resource.Ref]bool // resources from the root down to here
	open    bool
	above   bool // the resource already appears higher up on this branch
	loaded  bool
	loading bool
	err     error
}

type edgeMsg struct {
	tree  *treeScreen
	node  *tnode
	items []resource.Resource
	err   error
}

type flatNode struct {
	n      *tnode // nil for an info line
	prefix string
}

// treeScreen shows a resource and its relations, loaded lazily.
type treeScreen struct {
	root   *tnode
	flat   []flatNode
	cursor int
	offset int
}

func newTree(r resource.Resource) *treeScreen {
	return &treeScreen{root: &tnode{res: &r, path: map[resource.Ref]bool{r.Ref(): true}}}
}

func (t *treeScreen) crumb() string { return "relations" }

func (t *treeScreen) keys() []key.Binding {
	return []key.Binding{keys.Move, keys.Toggle, keys.Describe, keys.Reroot, keys.Back, keys.Help,
		keys.Copy, keys.Expand, keys.Collapse, keys.PgUp, keys.PgDown, keys.Quit}
}

func (t *treeScreen) busy() bool {
	busy := false
	walk(t.root, func(n *tnode) { busy = busy || n.loading })
	return busy
}

func walk(n *tnode, fn func(*tnode)) {
	fn(n)
	for _, k := range n.kids {
		walk(k, fn)
	}
}

func (t *treeScreen) init(m *Model) tea.Cmd { return t.expand(m, t.root) }

func expandable(n *tnode) bool {
	if n.edge != nil {
		return true
	}
	sp := resource.SpecFor(n.res.Kind)
	return sp != nil && len(sp.Edges) > 0 && !n.res.Missing && !n.above
}

// expand opens a node, creating relation groups / loading them on demand.
func (t *treeScreen) expand(m *Model, n *tnode) tea.Cmd {
	if !expandable(n) {
		return nil
	}
	n.open = true
	var cmds []tea.Cmd
	switch {
	case n.res != nil && !n.loaded:
		n.loaded = true
		sp := resource.SpecFor(n.res.Kind)
		for i := range sp.Edges {
			g := &tnode{edge: &sp.Edges[i], owner: *n.res, parent: n, path: n.path, open: !sp.Edges[i].Lazy}
			n.kids = append(n.kids, g)
			if !g.edge.Lazy {
				cmds = append(cmds, t.load(m, g))
			}
		}
	case n.edge != nil && !n.loaded && !n.loading:
		cmds = append(cmds, t.load(m, n))
	}
	t.flatten()
	return tea.Batch(cmds...)
}

func (t *treeScreen) load(m *Model, g *tnode) tea.Cmd {
	g.loading = true
	sess, owner, edge := m.sess, g.owner, g.edge
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		items, err := edge.Resolve(ctx, sess, owner)
		return edgeMsg{tree: t, node: g, items: items, err: err}
	}
}

// visible hides empty relation groups (and admin-only ones that are forbidden).
func visible(n *tnode) bool {
	switch {
	case n.res != nil, n.loading, !n.loaded:
		return true
	case len(n.kids) > 0:
		return true
	case n.err != nil:
		return !(n.edge.Quiet && resource.IsForbidden(n.err))
	}
	return false
}

func (t *treeScreen) flatten() {
	t.flat = t.flat[:0]
	var rec func(n *tnode, prefix string, last, root bool)
	rec = func(n *tnode, prefix string, last, root bool) {
		conn, child := "", ""
		if !root {
			conn, child = "├─ ", prefix+"│  "
			if last {
				conn, child = "└─ ", prefix+"   "
			}
		}
		t.flat = append(t.flat, flatNode{n, prefix + conn})
		if !n.open {
			return
		}
		var kids []*tnode
		pending := false
		for _, k := range n.kids {
			pending = pending || k.loading
			if visible(k) {
				kids = append(kids, k)
			}
		}
		if n.res != nil && len(kids) == 0 && !pending {
			t.flat = append(t.flat, flatNode{nil, child + "└─ "})
		}
		for i, k := range kids {
			rec(k, child, i == len(kids)-1, false)
		}
	}
	rec(t.root, "", true, true)
	t.cursor = max(0, min(t.cursor, len(t.flat)-1))
}

func (t *treeScreen) current() *tnode {
	if t.cursor < len(t.flat) {
		return t.flat[t.cursor].n
	}
	return nil
}

func (t *treeScreen) update(m *Model, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case edgeMsg:
		if msg.tree != t {
			return nil
		}
		g := msg.node
		g.loading, g.loaded, g.err, g.kids = false, true, msg.err, nil
		for _, it := range msg.items {
			if g.path[it.Ref()] { // shown, so relations look the same everywhere, but not expandable
				g.kids = append(g.kids, &tnode{res: &it, parent: g, path: g.path, above: true})
				continue
			}
			path := maps.Clone(g.path)
			path[it.Ref()] = true
			g.kids = append(g.kids, &tnode{res: &it, parent: g, path: path})
		}
		t.flatten()
	case tea.KeyPressMsg:
		n := t.current()
		switch {
		case key.Matches(msg, keys.Up):
			t.cursor = max(0, t.cursor-1)
		case key.Matches(msg, keys.Down):
			t.cursor = min(len(t.flat)-1, t.cursor+1)
		case key.Matches(msg, keys.PgUp):
			t.cursor = max(0, t.cursor-10)
		case key.Matches(msg, keys.PgDown):
			t.cursor = min(len(t.flat)-1, t.cursor+10)
		case key.Matches(msg, keys.Back):
			return pop
		case n == nil:
		case key.Matches(msg, keys.Toggle):
			if n.open && n != t.root {
				n.open = false
				t.flatten()
				return nil
			}
			return t.expand(m, n)
		case key.Matches(msg, keys.Expand):
			return t.expand(m, n)
		case key.Matches(msg, keys.Collapse):
			if n.open && n != t.root {
				n.open = false
			} else if n.parent != nil {
				for i, f := range t.flat {
					if f.n == n.parent {
						t.cursor = i
					}
				}
			}
			t.flatten()
		case key.Matches(msg, keys.Describe) && n.res != nil && !n.res.Missing:
			return push(newDescribe(m, *n.res))
		case key.Matches(msg, keys.Reroot) && n.res != nil && expandable(n):
			return push(newTree(*n.res))
		case key.Matches(msg, keys.Copy) && n.res != nil:
			return copyMenu(m, *n.res)
		}
	}
	return nil
}

func (t *treeScreen) view(m *Model, w, h int) []string {
	th := m.th
	r := t.root.res
	out := []string{th.title("Relations", r.Kind, label(*r)), ""}
	body := h - len(out)
	if t.cursor < t.offset {
		t.offset = t.cursor
	}
	if t.cursor >= t.offset+body {
		t.offset = t.cursor - body + 1
	}
	for i := t.offset; i < min(len(t.flat), t.offset+body); i++ {
		var bg color.Color
		if i == t.cursor {
			bg = th.selBG
		}
		out = append(out, t.nodeLine(m, t.flat[i], i == t.cursor).render(w, bg))
	}
	return fill(out, h)
}

func (t *treeScreen) nodeLine(m *Model, f flatNode, sel bool) line {
	th := m.th
	var l line
	if sel {
		l.add("▌ ", th.fg(th.accent))
	} else {
		l.add("  ", th.fg(th.faint))
	}
	l.add(f.prefix, th.fg(th.border))
	n := f.n
	if n == nil {
		l.add("no related resources", th.fg(th.muted))
		return l
	}
	marker := "  "
	if expandable(n) && !(n.edge != nil && n.loaded && len(n.kids) == 0) {
		marker = map[bool]string{true: "▾ ", false: "▸ "}[n.open]
	}
	l.add(marker, th.fg(th.accent))
	if n.edge != nil {
		l.add(n.edge.Name, th.fg(th.accent).Bold(true))
		switch {
		case n.loading:
			l.add("  "+m.spin.View()+" loading", th.fg(th.muted))
		case n.err != nil && len(n.kids) == 0:
			msg := resource.ShortError(n.err)
			if resource.IsForbidden(n.err) {
				msg += " – admin only?"
			}
			l.add("  "+msg, th.fg(th.bad))
		case !n.loaded:
			l.add("  enter to search", th.fg(th.muted))
		default:
			l.add(" ", th.fg(th.muted))
			l.addSeg(th.badge(fmt.Sprint(len(n.kids))))
		}
		return l
	}
	r := n.res
	if r.Missing {
		l.add("✕ ", th.fg(th.bad))
		l.add(kindLabel(r.Kind)+" ", th.fg(th.kindColor(r.Kind)))
		l.add(r.ID+"  not found – dangling reference", th.fg(th.bad))
		return l
	}
	c, dot := th.status(r.Status)
	l.add(dot+" ", th.fg(c))
	l.add(kindLabel(r.Kind)+" ", th.fg(th.kindColor(r.Kind)))
	if n.above {
		l.add(label(*r), th.fg(th.muted))
		l.add("  ↩ above", th.fg(th.faint))
		return l
	}
	l.add(label(*r), th.fg(th.text).Bold(true))
	if r.Info != "" {
		l.add("  "+r.Info, th.fg(th.muted))
	}
	if k := resource.K8sLabel(*r); k != "" {
		l.add("  ⎈ "+k, th.fg(th.k8s))
	}
	return l
}
