package tui

import (
	"bytes"
	"encoding/json"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"github.com/alecthomas/chroma/v2/quick"
	"sigs.k8s.io/yaml"

	"github.com/Wieneo/o9s/internal/resource"
)

// describeScreen shows a resource as highlighted YAML.
type describeScreen struct {
	res resource.Resource
	vp  viewport.Model
}

func newDescribe(m *Model, r resource.Resource) *describeScreen {
	d := &describeScreen{res: r, vp: viewport.New()}
	d.vp.SetContent(highlightYAML(toYAML(r.Raw), m.th.dark))
	return d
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

func (d *describeScreen) keys() []key.Binding {
	return []key.Binding{keys.Move, keys.PgUp, keys.PgDown, keys.Back, keys.Quit}
}

func (d *describeScreen) update(_ *Model, msg tea.Msg) tea.Cmd {
	if km, ok := msg.(tea.KeyPressMsg); ok {
		if key.Matches(km, keys.Back) {
			return pop
		}
		var cmd tea.Cmd
		d.vp, cmd = d.vp.Update(km)
		return cmd
	}
	return nil
}

func (d *describeScreen) view(m *Model, w, h int) []string {
	title := m.th.title("Describe", d.res.Kind, label(d.res))
	d.vp.SetWidth(w - 2)
	d.vp.SetHeight(max(1, h-2))
	out := []string{title, ""}
	for _, l := range splitLines(d.vp.View()) {
		out = append(out, " "+l)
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
