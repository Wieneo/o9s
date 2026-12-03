package ui

import (
	"context"
	"fmt"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/Wieneo/o9s/internal/resource"
)

// statusView shows Octavia's operational status tree of a load balancer
// (listeners → pools → health monitor and members) and refreshes it, which
// makes "why is it DEGRADED?" and failovers easy to follow.
type statusView struct {
	*tview.TreeView
	app    *App
	lb     resource.Resource
	ticker *time.Ticker
	done   chan struct{}
	busy   bool
}

func newStatusView(a *App, lb resource.Resource) *statusView {
	v := &statusView{TreeView: tview.NewTreeView(), app: a, lb: lb}
	v.SetGraphics(true).SetGraphicsColor(colorBorder)
	v.SetBorder(true).SetBorderColor(colorBorder).SetBorderPadding(0, 0, 1, 1)
	v.SetTitle(fmt.Sprintf(" [%s::b]health[-::-]: lb [white::b]%s[-::-] ", colorTitle, tview.Escape(lb.Display())))
	v.SetRoot(tview.NewTreeNode("[gray]loading status…").SetSelectable(false))
	v.SetInputCapture(v.keys)
	v.SetSelectedFunc(func(n *tview.TreeNode) { v.open(n, false) })
	return v
}

func (v *statusView) crumb() string { return "lb health" }
func (v *statusView) hints() []hint {
	return []hint{{"enter", "relations"}, {"d", "describe"}, {"ctrl-r", "refresh"}}
}

func (v *statusView) start() {
	v.fetch()
	v.done = make(chan struct{})
	v.ticker = time.NewTicker(5 * time.Second)
	go func(tick <-chan time.Time, done chan struct{}) {
		for {
			select {
			case <-done:
				return
			case <-tick:
				v.app.QueueUpdateDraw(v.fetch)
			}
		}
	}(v.ticker.C, v.done)
}

func (v *statusView) stop() {
	if v.ticker != nil {
		v.ticker.Stop()
		close(v.done)
		v.ticker = nil
	}
}

func (v *statusView) fetch() {
	if v.busy {
		return
	}
	v.busy = true
	sess, id := v.app.session, v.lb.ID
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		st, err := resource.LoadBalancerStatus(ctx, sess, id)
		v.app.QueueUpdateDraw(func() {
			v.busy = false
			if err != nil {
				v.app.flash(flashErr, "lb status: %s", resource.ShortError(err))
				return
			}
			v.show(st)
		})
	}()
}

func statusText(n resource.StatusNode) string {
	name := n.Name
	if name == "" {
		name = resource.Short(n.ID)
	}
	status := n.Prov
	if n.Oper != "" {
		status += "/" + n.Oper
	}
	text := fmt.Sprintf("[%s]%s[-] [white::b]%s[-::-]  [%s]%s[-]", colorKind, kindLabel(n.Kind), tview.Escape(name),
		colorName(statusColor(n.Status())), status)
	if n.Detail != "" {
		text += "  [gray]" + tview.Escape(n.Detail) + "[-]"
	}
	return text
}

func (v *statusView) build(n resource.StatusNode) *tview.TreeNode {
	node := tview.NewTreeNode(statusText(n)).SetReference(n).SetExpanded(true)
	for _, c := range n.Children {
		node.AddChild(v.build(c))
	}
	return node
}

func (v *statusView) show(st resource.StatusNode) {
	var cur resource.Ref
	if n := v.GetCurrentNode(); n != nil {
		if sn, ok := n.GetReference().(resource.StatusNode); ok {
			cur = sn.Ref()
		}
	}
	root := v.build(st)
	v.SetRoot(root).SetCurrentNode(root)
	root.Walk(func(n, _ *tview.TreeNode) bool {
		if sn, ok := n.GetReference().(resource.StatusNode); ok && sn.Ref() == cur {
			v.SetCurrentNode(n)
		}
		return true
	})
	summary := "[lime]all ACTIVE/ONLINE[-]"
	if p := st.Problems(); p > 0 {
		summary = fmt.Sprintf("[orangered::b]%d not ACTIVE/ONLINE[-::-]", p)
	}
	v.SetTitle(fmt.Sprintf(" [%s::b]health[-::-]: lb [white::b]%s[-::-]  %s ", colorTitle, tview.Escape(v.lb.Display()), summary))
}

// open resolves a status node to its full resource (relations or describe).
func (v *statusView) open(n *tview.TreeNode, describe bool) {
	sn, ok := n.GetReference().(resource.StatusNode)
	if !ok {
		return
	}
	sess := v.app.session
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		r, err := resource.SpecFor(sn.Kind).Get(ctx, sess, sn.Ref())
		v.app.QueueUpdateDraw(func() {
			if err != nil {
				v.app.flash(flashErr, "%s: %s", sn.Name, resource.ShortError(err))
				return
			}
			if describe {
				v.app.describe(r)
			} else {
				v.app.push(newTreeView(v.app, r))
			}
		})
	}()
}

func (v *statusView) keys(ev *tcell.EventKey) *tcell.EventKey {
	switch {
	case ev.Key() == tcell.KeyCtrlR:
		v.fetch()
		return nil
	case ev.Rune() == 'd':
		if n := v.GetCurrentNode(); n != nil {
			v.open(n, true)
		}
		return nil
	}
	return ev
}
