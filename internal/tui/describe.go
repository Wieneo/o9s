package tui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/alecthomas/chroma/v2/quick"
	"sigs.k8s.io/yaml"

	"github.com/Wieneo/o9s/internal/resource"
)

// describeScreen shows a resource as highlighted YAML; / searches it.
type describeScreen struct {
	res   resource.Resource
	vp    viewport.Model
	plain []string // the YAML lines, for searching
	hl    []string // the same lines highlighted

	input     textinput.Model
	searching bool // the search input has focus
	query     string
	matches   []int // line numbers
	cur       int   // index into matches
}

func newDescribe(m *Model, r resource.Resource) *describeScreen {
	src := toYAML(r.Raw)
	d := &describeScreen{res: r, vp: viewport.New(), input: newInput(m, "/ ", "search…")}
	d.plain = strings.Split(strings.TrimRight(src, "\n"), "\n")
	d.hl = strings.Split(strings.TrimRight(highlightYAML(src, m.th.dark), "\n"), "\n")
	if len(d.hl) != len(d.plain) { // highlighting changed the lines: search the plain text only
		d.hl = d.plain
	}
	d.render(m)
	return d
}

// render sets the viewport content: matching lines are shown plain with the
// match marked, the current one with a bar in the gutter.
func (d *describeScreen) render(m *Model) {
	th := m.th
	isMatch := map[int]bool{}
	for _, i := range d.matches {
		isMatch[i] = true
	}
	q := strings.ToLower(d.query)
	var b strings.Builder
	for i, l := range d.hl {
		gutter := "  "
		switch {
		case len(d.matches) > 0 && d.matches[d.cur] == i:
			gutter = th.fg(th.accent).Bold(true).Render("▌ ")
		case isMatch[i]:
			gutter = th.fg(th.warn).Render("│ ")
		}
		if isMatch[i] && q != "" {
			l = markAll(d.plain[i], q, th.fg(th.text), lipgloss.NewStyle().Foreground(th.onAccent).Background(th.accent).Bold(true))
		}
		b.WriteString(gutter + l + "\n")
	}
	d.vp.SetContent(strings.TrimRight(b.String(), "\n"))
}

// markAll styles every case-insensitive occurrence of q in s.
func markAll(s, q string, base, mark lipgloss.Style) string {
	var b strings.Builder
	lower := strings.ToLower(s)
	for {
		i := strings.Index(lower, q)
		if i < 0 || q == "" {
			b.WriteString(base.Render(s))
			return b.String()
		}
		b.WriteString(base.Render(s[:i]) + mark.Render(s[i:i+len(q)]))
		s, lower = s[i+len(q):], lower[i+len(q):]
	}
}

// search finds the lines containing the query and jumps to the first one
// at or after the current position.
func (d *describeScreen) search(m *Model, q string) {
	d.query, d.matches, d.cur = q, nil, 0
	if q != "" {
		lq := strings.ToLower(q)
		for i, l := range d.plain {
			if strings.Contains(strings.ToLower(l), lq) {
				d.matches = append(d.matches, i)
			}
		}
		for j, i := range d.matches {
			if i >= d.vp.YOffset() {
				d.cur = j
				break
			}
		}
	}
	d.render(m)
	d.show()
}

// show scrolls the current match into the upper third of the view.
func (d *describeScreen) show() {
	if len(d.matches) > 0 {
		d.vp.SetYOffset(max(0, d.matches[d.cur]-d.vp.Height()/3))
	}
}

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

func highlightYAML(src string, dark bool) string {
	style := "catppuccin-latte"
	if dark {
		style = "catppuccin-mocha"
	}
	var b bytes.Buffer
	if err := quick.Highlight(&b, src, "yaml", "terminal16m", style); err != nil {
		return src
	}
	return b.String()
}

func (d *describeScreen) init(*Model) tea.Cmd { return nil }
func (d *describeScreen) crumb() string       { return "describe" }
func (d *describeScreen) busy() bool          { return false }

var (
	keySearch = key.NewBinding(key.WithKeys("/"), key.WithHelp("/", "search"))
	keyNext   = key.NewBinding(key.WithKeys("n"), key.WithHelp("n", "next match"))
	keyPrev   = key.NewBinding(key.WithKeys("N"), key.WithHelp("N", "previous"))
)

func (d *describeScreen) keys() []key.Binding {
	if d.searching {
		return []key.Binding{key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "done")), keys.ClearInput}
	}
	if len(d.matches) > 0 {
		return []key.Binding{keyNext, keyPrev, keySearch, keys.Move, keys.PgUp, keys.PgDown, keys.Back}
	}
	return []key.Binding{keySearch, keys.Move, keys.PgUp, keys.PgDown, keys.Back}
}

func (d *describeScreen) update(m *Model, msg tea.Msg) tea.Cmd {
	if pm, ok := msg.(tea.PasteMsg); ok {
		if !d.searching {
			return nil
		}
		var cmd tea.Cmd
		d.input, cmd = d.input.Update(pm)
		d.search(m, d.input.Value())
		return cmd
	}
	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return nil
	}
	if d.searching {
		switch km.String() {
		case "enter":
			d.searching, m.typing = false, false
			d.input.Blur()
		case "esc":
			d.searching, m.typing = false, false
			d.input.Blur()
			d.input.SetValue("")
			d.search(m, "")
		default:
			var cmd tea.Cmd
			d.input, cmd = d.input.Update(km)
			d.search(m, d.input.Value()) // as you type
			return cmd
		}
		return nil
	}
	switch {
	case key.Matches(km, keySearch):
		d.searching, m.typing = true, true
		d.input.SetValue("")
		return d.input.Focus()
	case key.Matches(km, keyNext) && len(d.matches) > 0:
		d.cur = (d.cur + 1) % len(d.matches)
		d.render(m)
		d.show()
	case key.Matches(km, keyPrev) && len(d.matches) > 0:
		d.cur = (d.cur + len(d.matches) - 1) % len(d.matches)
		d.render(m)
		d.show()
	case km.String() == "esc" && d.query != "":
		d.search(m, "") // first esc clears the search, the next one goes back
	case key.Matches(km, keys.Back):
		return pop
	default:
		var cmd tea.Cmd
		d.vp, cmd = d.vp.Update(km)
		return cmd
	}
	return nil
}

func (d *describeScreen) view(m *Model, w, h int) []string {
	th := m.th
	title := th.title("Describe", d.res.Kind, label(d.res))
	switch {
	case d.searching && d.query != "" && len(d.matches) == 0:
		title += "    " + d.input.View() + "  " + th.fg(th.warn).Render("no match")
	case d.searching && d.query != "":
		title += "    " + d.input.View() + "  " + th.fg(th.accent).Bold(true).Render(fmt.Sprintf("match %d/%d", d.cur+1, len(d.matches)))
	case d.searching:
		title += "    " + d.input.View()
	case d.query != "" && len(d.matches) == 0:
		title += "    " + th.fg(th.warn).Render("no match for “"+d.query+"”")
	case d.query != "":
		title += "    " + th.fg(th.accent).Bold(true).Render(fmt.Sprintf("match %d/%d", d.cur+1, len(d.matches))) +
			th.fg(th.muted).Render(" for “"+d.query+"” · n next · N previous")
	}
	d.vp.SetWidth(w - 1)
	d.vp.SetHeight(max(1, h-2))
	out := []string{title, ""}
	for _, l := range splitLines(d.vp.View()) {
		out = append(out, l)
	}
	return fill(out, h)
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}
