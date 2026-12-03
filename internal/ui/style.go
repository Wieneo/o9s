package ui

import (
	"regexp"
	"strings"

	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/Wieneo/o9s/internal/resource"
)

// Palette, loosely following k9s' default skin.
var (
	colorBorder    = tcell.ColorDodgerBlue
	colorTitle     = "aqua"
	colorCount     = "papayawhip"
	colorFilter    = "seagreen"
	colorKey       = "dodgerblue"
	colorInfoLabel = "orange"
	colorGroup     = "fuchsia"
	colorKind      = "skyblue"

	colorOK       = tcell.ColorAqua
	colorPending  = tcell.ColorDarkOrange
	colorWarn     = tcell.ColorYellow
	colorBad      = tcell.ColorOrangeRed
	colorInactive = tcell.ColorSlateGray
)

type statusClass int

const (
	classOK statusClass = iota
	classPending
	classWarn
	classBad
	classInactive
)

// classify maps the many OpenStack status vocabularies onto five classes.
func classify(status string) statusClass {
	s := strings.ToUpper(status)
	switch {
	case s == "":
		return classOK
	case strings.HasPrefix(s, "ERROR") || strings.Contains(s, "FAIL") ||
		s == "OFFLINE" || s == "NOT FOUND" || s == "KILLED" || s == "DELETED" || s == "SOFT_DELETED":
		return classBad
	case strings.HasPrefix(s, "PENDING") || strings.HasSuffix(s, "ING") || s == "BUILD" || s == "REBOOT" ||
		s == "HARD_REBOOT" || s == "RESIZE" || s == "VERIFY_RESIZE" || s == "MIGRATING" || s == "QUEUED" ||
		s == "BOOTING" || s == "REBUILD" || s == "UPLOADING":
		return classPending
	case s == "DEGRADED" || s == "DRAINING" || s == "PAUSED" || s == "SUSPENDED":
		return classWarn
	case s == "SHUTOFF" || s == "STOPPED" || s == "DOWN" || s == "DISABLED" || strings.HasPrefix(s, "SHELVED") ||
		s == "DEACTIVATED" || s == "INACTIVE":
		return classInactive
	}
	return classOK
}

func statusColor(status string) tcell.Color {
	switch classify(status) {
	case classPending:
		return colorPending
	case classWarn:
		return colorWarn
	case classBad:
		return colorBad
	case classInactive:
		return colorInactive
	}
	return colorOK
}

func colorName(c tcell.Color) string {
	for name, v := range tcell.ColorNames {
		if v == c {
			return name
		}
	}
	return "white"
}

// kindLabels are compact names used in trees and messages.
var kindLabels = map[resource.Kind]string{
	resource.KindLoadBalancer:  "lb",
	resource.KindFloatingIP:    "fip",
	resource.KindSecGroup:      "secgroup",
	resource.KindHealthMonitor: "monitor",
}

func kindLabel(k resource.Kind) string {
	if l, ok := kindLabels[k]; ok {
		return l
	}
	return string(k)
}

// --- YAML highlighting -------------------------------------------------------------

// highlightYAML colours YAML with chroma's lexer and emits tview style tags.
func highlightYAML(src string) string {
	lexer := lexers.Get("yaml")
	if lexer == nil {
		return tview.Escape(src)
	}
	it, err := chroma.Coalesce(lexer).Tokenise(nil, src)
	if err != nil {
		return tview.Escape(src)
	}
	var b strings.Builder
	for tok := it(); tok != chroma.EOF; tok = it() {
		text := tview.Escape(tok.Value)
		color := ""
		switch {
		case tok.Type.InCategory(chroma.Comment):
			color = "gray"
		case tok.Type == chroma.NameTag || tok.Type.InSubCategory(chroma.NameAttribute):
			color = "steelblue"
		case tok.Type.InCategory(chroma.Keyword), tok.Type.InSubCategory(chroma.LiteralNumber):
			color = "orange"
		case tok.Type.InCategory(chroma.Literal):
			color = "papayawhip"
		case tok.Type.InCategory(chroma.Punctuation):
			color = "white"
		}
		if color == "" || strings.TrimSpace(text) == "" {
			b.WriteString(text)
		} else {
			b.WriteString("[" + color + "]" + text + "[-]")
		}
	}
	return b.String()
}

var ansiRe = regexp.MustCompile(`\x1b(\[[0-9;?]*[ -/]*[@-~]|\][^\a]*(\a|\x1b\\)|[@-Z\\-_])`)

// stripANSI removes terminal escape sequences from console output.
func stripANSI(s string) string {
	s = ansiRe.ReplaceAllString(s, "")
	return strings.ReplaceAll(s, "\r", "")
}
