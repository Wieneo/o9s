// Package tui is an experimental Bubble Tea front end for o9s: tabs, a
// table with a live relations preview, the relations tree and describe.
// It is read-only – actions live in the classic UI for now.
package tui

import (
	"image/color"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/Wieneo/o9s/internal/resource"
)

// theme holds a soft palette that adapts to light and dark terminals.
type theme struct {
	dark                             bool
	accent, accent2, onAccent        color.Color
	text, muted, faint, surface      color.Color
	selBG, selDim, border, k8s       color.Color
	ok, warn, bad, pending, inactive color.Color
	compute, network, lbaas, storage color.Color
}

func newTheme(dark bool) theme {
	ld, c := lipgloss.LightDark(dark), lipgloss.Color
	return theme{
		dark:     dark,
		accent:   ld(c("#6D28D9"), c("#A78BFA")),
		accent2:  ld(c("#DB2777"), c("#F472B6")),
		onAccent: ld(c("#FFFFFF"), c("#1B1530")),
		text:     ld(c("#1F2937"), c("#E5E7EB")),
		muted:    ld(c("#6B7280"), c("#8B93A7")),
		faint:    ld(c("#C0C4CC"), c("#3F4454")),
		surface:  ld(c("#FAF8FF"), c("#16141F")),
		selBG:    ld(c("#DDD6FE"), c("#3A3163")), // the focused selection: clearly visible
		selDim:   ld(c("#F3F0FF"), c("#221E32")), // the selection of a column without focus
		border:   ld(c("#C4B5FD"), c("#4C4570")),
		k8s:      ld(c("#4F46E5"), c("#818CF8")),
		ok:       ld(c("#059669"), c("#34D399")),
		warn:     ld(c("#B45309"), c("#FBBF24")),
		bad:      ld(c("#DC2626"), c("#F87171")),
		pending:  ld(c("#C2410C"), c("#FB923C")),
		inactive: ld(c("#9CA3AF"), c("#6B7280")),
		compute:  ld(c("#0369A1"), c("#7DD3FC")),
		network:  ld(c("#0E7490"), c("#67E8F9")),
		lbaas:    ld(c("#BE185D"), c("#F9A8D4")),
		storage:  ld(c("#7C3AED"), c("#C4B5FD")),
	}
}

func (t theme) fg(c color.Color) lipgloss.Style { return lipgloss.NewStyle().Foreground(c) }

// status returns the colour and dot glyph for a resource status.
func (t theme) status(s string) (color.Color, string) {
	switch resource.Classify(s) {
	case resource.ClassPending:
		return t.pending, "●"
	case resource.ClassWarn:
		return t.warn, "●"
	case resource.ClassBad:
		return t.bad, "●"
	case resource.ClassInactive:
		return t.inactive, "○"
	}
	return t.ok, "●"
}

// pill renders a status as a tinted chip, e.g. " ACTIVE ".
func (t theme) pill(s string) seg {
	c, _ := t.status(s)
	tint := lipgloss.Blend1D(5, t.surface, c)[1]
	return seg{" " + s + " ", lipgloss.NewStyle().Foreground(c).Background(tint)}
}

// badge renders a small count chip, e.g. " 2 ".
func (t theme) badge(text string) seg {
	tint := lipgloss.Blend1D(5, t.surface, t.accent)[1]
	return seg{" " + text + " ", lipgloss.NewStyle().Foreground(t.accent).Background(tint)}
}

// title renders a screen title: a gradient word, then the resource.
func (t theme) title(word string, kind resource.Kind, name string) string {
	return " " + gradient(word, true, t.accent, t.accent2) + t.fg(t.muted).Render("  ·  ") +
		t.fg(t.kindColor(kind)).Render(kindLabel(kind)+" ") + t.fg(t.text).Bold(true).Render(name)
}

// kindColor groups kinds by service area.
func (t theme) kindColor(k resource.Kind) color.Color {
	switch k {
	case resource.KindServer, resource.KindFlavor, resource.KindImage:
		return t.compute
	case resource.KindNetwork, resource.KindSubnet, resource.KindPort, resource.KindRouter, resource.KindFloatingIP, resource.KindSecGroup:
		return t.network
	case resource.KindLoadBalancer, resource.KindListener, resource.KindPool, resource.KindMember, resource.KindHealthMonitor, resource.KindAmphora:
		return t.lbaas
	case resource.KindVolume, resource.KindSnapshot:
		return t.storage
	case resource.KindCluster:
		return t.k8s
	}
	return t.muted
}

// gradient colours each cell of s along the given colour stops.
func gradient(s string, bold bool, stops ...color.Color) string {
	runes := []rune(s)
	if len(runes) == 0 {
		return ""
	}
	cols := lipgloss.Blend1D(len(runes), stops...)
	var b strings.Builder
	for i, r := range runes {
		b.WriteString(lipgloss.NewStyle().Foreground(cols[i]).Bold(bold).Render(string(r)))
	}
	return b.String()
}

// seg is a piece of plain text with a style; a line is rendered from
// segments so it can be truncated and highlighted without breaking ANSI.
type seg struct {
	text  string
	style lipgloss.Style
}

type line []seg

func (l *line) add(text string, st lipgloss.Style) { *l = append(*l, seg{text, st}) }
func (l *line) addSeg(s seg)                       { *l = append(*l, s) }

// render truncates/pads the line to exactly width cells, optionally on a
// background colour (selection). Segments with their own background keep it.
func (l line) render(width int, bg color.Color) string {
	var b strings.Builder
	used := 0
	for _, s := range l {
		if used >= width {
			break
		}
		text := s.text
		if w := ansi.StringWidth(text); used+w > width {
			text = ansi.Truncate(text, width-used, "…")
		}
		st := s.style
		if _, unset := st.GetBackground().(lipgloss.NoColor); bg != nil && unset {
			st = st.Background(bg)
		}
		b.WriteString(st.Render(text))
		used += ansi.StringWidth(text)
	}
	if used < width {
		st := lipgloss.NewStyle()
		if bg != nil {
			st = st.Background(bg)
		}
		b.WriteString(st.Render(strings.Repeat(" ", width-used)))
	}
	return b.String()
}

// box draws a rounded panel whose border runs along a gradient, with the
// title set into the top edge.
func (t theme) box(title string, body []line, width, height int, bright bool) []string {
	rendered := make([]string, len(body))
	for i, l := range body {
		rendered[i] = l.render(width-4, nil)
	}
	return t.boxRendered(title, rendered, width, height, bright)
}

// boxRendered is box for lines that are already styled (e.g. a huh form).
func (t theme) boxRendered(title string, body []string, width, height int, bright bool) []string {
	from, to := t.border, t.accent
	if bright {
		from, to = t.accent, t.accent2
	}
	cols := lipgloss.Blend1D(max(width, 2), from, to)
	edge := func(s string) string { // colour a full-width border row
		var b strings.Builder
		for i, r := range []rune(s) {
			b.WriteString(t.fg(cols[min(i, len(cols)-1)]).Render(string(r)))
		}
		return b.String()
	}
	titleW := ansi.StringWidth(title)
	top := edge("╭─ ") + t.fg(t.text).Bold(true).Render(title) +
		gradientTail(" "+strings.Repeat("─", max(0, width-5-titleW))+"╮", cols[min(3+titleW, len(cols)-1):], t)
	out := []string{top}
	left, right := t.fg(cols[0]).Render("│ "), t.fg(cols[len(cols)-1]).Render(" │")
	for i := 0; i < height-2; i++ {
		l := ""
		if i < len(body) {
			l = ansi.Truncate(body[i], width-4, "…")
		}
		out = append(out, left+padRight(l, width-4)+"\x1b[0m"+right)
	}
	return append(out, edge("╰"+strings.Repeat("─", max(0, width-2))+"╯"))
}

func gradientTail(s string, cols []color.Color, t theme) string {
	var b strings.Builder
	for i, r := range []rune(s) {
		b.WriteString(t.fg(cols[min(i, len(cols)-1)]).Render(string(r)))
	}
	return b.String()
}

// fill pads a list of rendered lines to exactly h lines.
func fill(lines []string, h int) []string {
	for len(lines) < h {
		lines = append(lines, "")
	}
	return lines[:max(h, 0)]
}

var kindTitles = map[resource.Kind]string{
	resource.KindServer: "Servers", resource.KindLoadBalancer: "Load balancers", resource.KindAmphora: "Amphorae",
	resource.KindVolume: "Volumes", resource.KindNetwork: "Networks", resource.KindFloatingIP: "Floating IPs",
	resource.KindCluster: "Clusters", resource.KindSecGroup: "Security groups", resource.KindPort: "Ports",
	resource.KindRouter: "Routers", resource.KindSubnet: "Subnets", resource.KindImage: "Images",
	resource.KindFlavor: "Flavors", resource.KindSnapshot: "Snapshots", resource.KindListener: "Listeners",
	resource.KindPool: "Pools", resource.KindHealthMonitor: "Health monitors", resource.KindProject: "Projects",
	resource.KindCloud: "Clouds",
}

var kindLabels = map[resource.Kind]string{
	resource.KindLoadBalancer: "lb", resource.KindFloatingIP: "fip", resource.KindHealthMonitor: "monitor",
}

func kindLabel(k resource.Kind) string {
	if l, ok := kindLabels[k]; ok {
		return l
	}
	return string(k)
}
