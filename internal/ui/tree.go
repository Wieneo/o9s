package ui

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/Wieneo/o9s/internal/cloud"
	"github.com/Wieneo/o9s/internal/resource"
)

type loadState int

const (
	stateIdle loadState = iota
	stateLoading
	stateLoaded
)

// nodeData is attached to every tree node. A node is either a resource or a
// relation group ("Amphorae (2)") below a resource.
type nodeData struct {
	res   *resource.Resource // resource node
	edge  *resource.Edge     // group node
	owner resource.Resource  // group node: the resource the edge starts at
	state loadState
	seq   int
	path  map[resource.Ref]bool // resources from the root down to here

	groups []*tview.TreeNode   // resource node: all relation groups
	items  []resource.Resource // group node: resolved targets
	err    error               // group node: resolve error
	shown  int                 // group node: targets not hidden as cycles
}

// treeView shows a resource and its relations, resolved lazily, k9s-xray style.
type treeView struct {
	*tview.TreeView
	app       *App
	rootRes   resource.Resource
	showEmpty bool
}

func newTreeView(a *App, r resource.Resource) *treeView {
	t := &treeView{TreeView: tview.NewTreeView(), app: a, rootRes: r}
	t.SetGraphics(true).SetGraphicsColor(colorBorder)
	t.SetBorder(true).SetBorderColor(colorBorder).SetBorderPadding(0, 0, 1, 1)
	t.SetTitle(fmt.Sprintf(" [%s::b]relations[-::-]: %s [white::b]%s[-::-] ", colorTitle, kindLabel(r.Kind), tview.Escape(r.Display())))
	root := t.resourceNode(r, nil)
	t.SetRoot(root).SetCurrentNode(root)
	t.SetSelectedFunc(t.toggle)
	t.SetChangedFunc(func(*tview.TreeNode) { a.updateChrome() }) // hints follow the selection
	t.SetInputCapture(t.keys)
	t.expand(root)
	return t
}

func (t *treeView) crumb() string { return "relations" }

func (t *treeView) hints() []hint {
	hs := []hint{
		{"enter", "expand/collapse"}, {"o", "open"}, {"d", "describe"}, {"a", "actions"},
		{"ctrl-d", "delete"}, {"c", "copy id"}, {"e", "toggle empty"}, {"ctrl-r", "reload"},
	}
	return append(hs, kindHints(t.selectedKind())...)
}

func (t *treeView) selectedKind() resource.Kind {
	if r, ok := t.selectedResource(); ok {
		return r.Kind
	}
	return ""
}

func (t *treeView) start() {}
func (t *treeView) stop()  {}

func data(n *tview.TreeNode) *nodeData {
	if n == nil {
		return nil
	}
	d, _ := n.GetReference().(*nodeData)
	return d
}

func (t *treeView) resourceNode(r resource.Resource, parentPath map[resource.Ref]bool) *tview.TreeNode {
	path := maps.Clone(parentPath)
	if path == nil {
		path = map[resource.Ref]bool{}
	}
	path[r.Ref()] = true
	d := &nodeData{res: &r, path: path}
	n := tview.NewTreeNode("").SetReference(d).SetExpanded(false)
	t.renderNode(n)
	return n
}

func infoNode(text string) *tview.TreeNode {
	return tview.NewTreeNode("[gray]" + tview.Escape(text)).SetSelectable(false)
}

func expandable(r *resource.Resource) bool {
	sp := resource.SpecFor(r.Kind)
	return sp != nil && len(sp.Edges) > 0 && !r.Missing
}

// --- expansion & loading ---------------------------------------------------------------

func (t *treeView) toggle(n *tview.TreeNode) {
	if n.IsExpanded() {
		n.Collapse()
		t.renderNode(n)
		return
	}
	t.expand(n)
}

func (t *treeView) expand(n *tview.TreeNode) {
	d := data(n)
	if d == nil {
		return
	}
	switch {
	case d.res != nil && !expandable(d.res):
		return
	case d.res != nil && d.state == stateIdle:
		t.loadResource(n)
	case d.edge != nil && d.state == stateIdle:
		t.resolveGroup(n, n)
	}
	n.Expand()
	t.renderNode(n)
}

// loadResource creates one group per relation and resolves the eager ones
// concurrently; each group fills in as soon as its own lookup returns.
func (t *treeView) loadResource(n *tview.TreeNode) {
	d := data(n)
	d.state = stateLoaded
	d.groups = nil
	sp := resource.SpecFor(d.res.Kind)
	for i := range sp.Edges {
		e := &sp.Edges[i]
		gd := &nodeData{edge: e, owner: *d.res, path: d.path}
		g := tview.NewTreeNode("").SetReference(gd).SetExpanded(!e.Lazy)
		d.groups = append(d.groups, g)
		if !e.Lazy {
			t.resolveGroup(g, n)
		}
		t.renderNode(g)
	}
	t.applyVisibility(n)
}

func (t *treeView) resolveGroup(g, parent *tview.TreeNode) {
	gd := data(g)
	gd.state = stateLoading
	gd.seq++
	seq := gd.seq
	t.renderNode(g)
	sess, owner, edge := t.app.session, gd.owner, gd.edge
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		items, err := edge.Resolve(ctx, sess, owner)
		t.app.QueueUpdateDraw(func() {
			if gd.seq != seq {
				return
			}
			gd.state, gd.items, gd.err = stateLoaded, items, err
			t.fillGroup(g)
			if parent != g {
				t.applyVisibility(parent)
			} else if p := t.parentOf(g); p != nil {
				t.applyVisibility(p)
			}
		})
	}()
}

func (t *treeView) fillGroup(g *tview.TreeNode) {
	gd := data(g)
	g.ClearChildren()
	gd.shown = 0
	for _, it := range gd.items {
		if gd.path[it.Ref()] {
			continue // the resource we came from: avoid cycles
		}
		gd.shown++
		g.AddChild(t.resourceNode(it, gd.path))
	}
	if gd.err != nil && gd.shown > 0 {
		g.AddChild(infoNode("partial result: " + resource.ShortError(gd.err)))
	}
	t.renderNode(g)
}

func (t *treeView) visible(g *tview.TreeNode) bool {
	gd := data(g)
	switch {
	case gd.state != stateLoaded:
		return true
	case gd.err != nil && gd.shown == 0:
		return !(gd.edge.Quiet && resource.IsForbidden(gd.err))
	case gd.shown == 0:
		return t.showEmpty
	}
	return true
}

// applyVisibility hides empty relation groups unless "e" toggled them on.
func (t *treeView) applyVisibility(n *tview.TreeNode) {
	d := data(n)
	if d == nil || d.res == nil {
		return
	}
	var kids []*tview.TreeNode
	pending := false
	for _, g := range d.groups {
		if data(g).state == stateLoading {
			pending = true
		}
		if t.visible(g) {
			kids = append(kids, g)
		}
	}
	if len(kids) == 0 && !pending {
		kids = []*tview.TreeNode{infoNode("no related resources")}
	}
	cur := t.GetCurrentNode()
	n.SetChildren(kids)
	if cur != nil && t.parentOf(cur) == nil && cur != t.GetRoot() {
		t.SetCurrentNode(n)
	}
	t.renderNode(n)
}

func (t *treeView) parentOf(n *tview.TreeNode) *tview.TreeNode {
	path := t.GetPath(n)
	if len(path) < 2 {
		return nil
	}
	return path[len(path)-2]
}

// --- rendering -----------------------------------------------------------------------

func (t *treeView) renderNode(n *tview.TreeNode) {
	d := data(n)
	if d == nil {
		return
	}
	marker := "  "
	if d.res != nil {
		r := d.res
		if expandable(r) {
			marker = map[bool]string{true: "▾ ", false: "▸ "}[n.IsExpanded()]
		}
		if r.Missing {
			n.SetText(fmt.Sprintf("%s[%s]%s[-] [orangered::b]%s[-::-]  [orangered]not found (dangling reference)[-]",
				marker, colorKind, kindLabel(r.Kind), tview.Escape(r.ID)))
			return
		}
		text := fmt.Sprintf("%s[%s]%s[-] [white::b]%s[-::-]  [%s]%s[-]",
			marker, colorKind, kindLabel(r.Kind), tview.Escape(r.Display()), colorName(statusColor(r.Status)), tview.Escape(r.Info))
		if k8s := resource.K8sLabel(*r); k8s != "" {
			text += "  [teal]⎈ " + tview.Escape(k8s) + "[-]"
		}
		n.SetText(text)
		return
	}
	name := tview.Escape(d.edge.Name)
	switch {
	case d.state == stateIdle:
		n.SetText(fmt.Sprintf("▸ [%s::b]%s[-::-] [gray](expand to search)[-]", colorGroup, name))
	case d.state == stateLoading:
		n.SetText(fmt.Sprintf("%s[%s::b]%s[-::-] [gray]⟳ loading…[-]", marker, colorGroup, name))
	case d.err != nil && d.shown == 0:
		msg := resource.ShortError(d.err)
		if resource.IsForbidden(d.err) {
			msg += " – admin only?"
		}
		n.SetText(fmt.Sprintf("  [%s::b]%s[-::-] [orangered]%s[-]", colorGroup, name, tview.Escape(msg)))
	case d.shown == 0:
		n.SetText(fmt.Sprintf("  [%s]%s[-] [gray](none)[-]", colorGroup, name))
	default:
		marker = map[bool]string{true: "▾ ", false: "▸ "}[n.IsExpanded()]
		n.SetText(fmt.Sprintf("%s[%s::b]%s[-::-] [%s](%d)[-]", marker, colorGroup, name, colorCount, d.shown))
	}
}

// --- keys --------------------------------------------------------------------------------

func (t *treeView) selectedResource() (resource.Resource, bool) {
	d := data(t.GetCurrentNode())
	if d == nil || d.res == nil {
		return resource.Resource{}, false
	}
	return *d.res, true
}

// reloadAfterAction refreshes the group the node lives in, or the node itself.
func (t *treeView) reloadAfterAction(n *tview.TreeNode) func() {
	return func() {
		if p := t.parentOf(n); p != nil && data(p) != nil && data(p).edge != nil {
			t.resolveGroup(p, p)
			return
		}
		t.reload(n)
	}
}

// reload refetches a resource node (fresh status) and its relations, or
// re-resolves a group node.
func (t *treeView) reload(n *tview.TreeNode) {
	d := data(n)
	if d == nil {
		return
	}
	if d.edge != nil {
		t.resolveGroup(n, n)
		return
	}
	sess, r := t.app.session, *d.res
	sess.Forget()
	wasExpanded := n.IsExpanded()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		fresh, err := resource.SpecFor(r.Kind).Get(ctx, sess, r.Ref())
		if resource.IsNotFound(err) {
			fresh, err = resource.Missing(r.Kind, r.ID), nil
		}
		t.app.QueueUpdateDraw(func() {
			if err != nil {
				t.app.flash(flashErr, "reload %s: %s", r.Display(), resource.ShortError(err))
				return
			}
			fresh.ParentID = r.ParentID
			d.res = &fresh
			d.state = stateIdle
			n.ClearChildren()
			n.SetExpanded(false)
			if wasExpanded {
				t.expand(n)
			}
			t.renderNode(n)
		})
	}()
}

func (t *treeView) openNode(n *tview.TreeNode) {
	d := data(n)
	switch {
	case d == nil:
	case d.res != nil:
		if !d.res.Missing {
			t.app.push(newTreeView(t.app, *d.res))
		}
	case d.edge != nil:
		if d.state != stateLoaded || len(d.items) == 0 {
			t.app.flash(flashWarn, "nothing to open – expand %s first", d.edge.Name)
			return
		}
		sp := resource.SpecFor(d.items[0].Kind)
		owner, edge := d.owner, d.edge
		label := fmt.Sprintf("%s %s › %s", kindLabel(owner.Kind), owner.Display(), strings.ToLower(edge.Name))
		src := func(ctx context.Context, s *cloud.Session) ([]resource.Resource, error) {
			return edge.Resolve(ctx, s, owner)
		}
		t.app.push(newTableView(t.app, sp, label, src))
	}
}

func (t *treeView) keys(ev *tcell.EventKey) *tcell.EventKey {
	n := t.GetCurrentNode()
	r, isRes := t.selectedResource()
	switch ev.Key() {
	case tcell.KeyRight:
		if n != nil && !n.IsExpanded() {
			t.expand(n)
		}
		return nil
	case tcell.KeyLeft:
		if n != nil && n.IsExpanded() && len(n.GetChildren()) > 0 {
			n.Collapse()
			t.renderNode(n)
		} else if p := t.parentOf(n); p != nil {
			t.SetCurrentNode(p)
		}
		return nil
	case tcell.KeyCtrlR:
		t.reload(n)
		return nil
	case tcell.KeyCtrlD:
		if isRes {
			t.app.deleteResources([]resource.Resource{r}, t.reloadAfterAction(n))
		}
		return nil
	case tcell.KeyRune:
		switch ev.Rune() {
		case 'o':
			t.openNode(n)
			return nil
		case 'e':
			t.showEmpty = !t.showEmpty
			t.GetRoot().Walk(func(node, _ *tview.TreeNode) bool {
				if d := data(node); d != nil && d.res != nil && d.state == stateLoaded {
					t.applyVisibility(node)
				}
				return true
			})
			t.app.flash(flashInfo, "empty relations %s", map[bool]string{true: "shown", false: "hidden"}[t.showEmpty])
			return nil
		case 'd', 'y':
			if isRes && !r.Missing {
				t.app.describe(r)
			}
			return nil
		case 'a':
			if isRes {
				t.app.showActions([]resource.Resource{r}, t.reloadAfterAction(n))
			}
			return nil
		case 'l':
			if isRes {
				t.app.logs(r)
			}
			return nil
		case 's':
			if isRes {
				t.app.lbStatus(r)
			}
			return nil
		case 'c':
			if isRes {
				t.app.copy(r.ID)
			}
			return nil
		}
	}
	return ev
}
