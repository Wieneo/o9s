package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"sigs.k8s.io/yaml"

	"github.com/Wieneo/o9s/internal/resource"
)

// toYAML renders the raw API object with the API's own field names.
func toYAML(v any) string {
	j, err := json.Marshal(v)
	if err != nil {
		return err.Error()
	}
	y, err := yaml.JSONToYAML(j)
	if err != nil {
		return string(j)
	}
	return string(y)
}

// describeView shows a resource as highlighted YAML.
type describeView struct {
	*tview.TextView
	app  *App
	res  resource.Resource
	text string
	wrap bool
}

func newDescribeView(a *App, r resource.Resource) *describeView {
	v := &describeView{TextView: tview.NewTextView(), app: a, res: r}
	v.SetDynamicColors(true).SetWrap(false).SetScrollable(true)
	v.SetBorder(true).SetBorderColor(colorBorder).SetBorderPadding(0, 0, 1, 1)
	v.SetTitle(fmt.Sprintf(" [%s::b]describe[-::-]: %s [white::b]%s[-::-] ", colorTitle, kindLabel(r.Kind), tview.Escape(r.Display())))
	v.SetInputCapture(v.keys)
	v.show()
	return v
}

func (v *describeView) show() {
	v.text = toYAML(v.res.Raw)
	v.SetText(highlightYAML(v.text)).ScrollToBeginning()
}

func (v *describeView) crumb() string { return "describe" }
func (v *describeView) hints() []hint {
	return []hint{{"c", "copy yaml"}, {"w", "toggle wrap"}, {"ctrl-r", "reload"}, {"g/G", "top/bottom"}}
}
func (v *describeView) start() {}
func (v *describeView) stop()  {}

func (v *describeView) keys(ev *tcell.EventKey) *tcell.EventKey {
	switch {
	case ev.Key() == tcell.KeyCtrlR:
		sess, r := v.app.session, v.res
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			fresh, err := resource.SpecFor(r.Kind).Get(ctx, sess, r.Ref())
			v.app.QueueUpdateDraw(func() {
				if err != nil {
					v.app.flash(flashErr, "reload: %s", resource.ShortError(err))
					return
				}
				v.res = fresh
				v.show()
			})
		}()
		return nil
	case ev.Rune() == 'c':
		v.app.copy(v.text)
		return nil
	case ev.Rune() == 'w':
		v.wrap = !v.wrap
		v.SetWrap(v.wrap)
		return nil
	}
	return ev
}

// logView shows a server's console output and follows it.
type logView struct {
	*tview.TextView
	app    *App
	res    resource.Resource
	ticker *time.Ticker
	done   chan struct{}
	busy   bool
	wrap   bool
}

func newLogView(a *App, r resource.Resource) *logView {
	v := &logView{TextView: tview.NewTextView(), app: a, res: r, wrap: true}
	v.SetDynamicColors(false).SetWrap(true).SetScrollable(true)
	v.SetBorder(true).SetBorderColor(colorBorder).SetBorderPadding(0, 0, 1, 1)
	v.SetTitle(fmt.Sprintf(" [%s::b]console[-::-]: [white::b]%s[-::-] ", colorTitle, tview.Escape(r.Display())))
	v.SetInputCapture(func(ev *tcell.EventKey) *tcell.EventKey {
		if ev.Key() == tcell.KeyCtrlR {
			v.fetch()
			return nil
		}
		if ev.Rune() == 'w' {
			v.wrap = !v.wrap
			v.SetWrap(v.wrap)
			return nil
		}
		return ev
	})
	v.SetText("loading console output…")
	return v
}

func (v *logView) crumb() string { return "console" }
func (v *logView) hints() []hint {
	return []hint{{"ctrl-r", "refresh"}, {"w", "toggle wrap"}, {"g/G", "top/bottom"}}
}

func (v *logView) start() {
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

func (v *logView) stop() {
	if v.ticker != nil {
		v.ticker.Stop()
		close(v.done)
		v.ticker = nil
	}
}

func (v *logView) fetch() {
	if v.busy {
		return
	}
	v.busy = true
	sess, r := v.app.session, v.res
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		out, err := resource.SpecFor(r.Kind).Logs(ctx, sess, r)
		v.app.QueueUpdateDraw(func() {
			v.busy = false
			if err != nil {
				v.app.flash(flashErr, "console log: %s", resource.ShortError(err))
				return
			}
			row, _ := v.GetScrollOffset()
			_, _, _, height := v.GetInnerRect()
			atEnd := row+height >= v.GetOriginalLineCount()-1
			v.SetText(stripANSI(out))
			if atEnd {
				v.ScrollToEnd()
			}
		})
	}()
}
