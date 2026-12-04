package tui

import (
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/Wieneo/o9s/internal/resource"
)

var keySort = key.NewBinding(key.WithKeys("S"), key.WithHelp("S", "sort"))

// sortRows orders a list by the chosen column (t.sortCol, t.sortDesc) –
// by kind and name when none is chosen, and as the tie-breaker.
func sortRows(t *tab) {
	slices.SortStableFunc(t.rows, func(x, y resource.Resource) int {
		if c := strings.Compare(string(x.Kind), string(y.Kind)); c != 0 && t.kind == "" {
			return c
		}
		return strings.Compare(strings.ToLower(x.Display()), strings.ToLower(y.Display()))
	})
	if t.sortCol == "" {
		return
	}
	i := slices.IndexFunc(columns(t), func(c column) bool { return c.title == t.sortCol })
	if i < 0 {
		return // the column is gone (e.g. hidden because all rows agree)
	}
	col := columns(t)[i]
	slices.SortStableFunc(t.rows, func(x, y resource.Resource) int {
		c := compareCells(col, x, y)
		if t.sortDesc {
			c = -c
		}
		return c
	})
}

// severity orders status classes: problems first.
var severity = map[resource.StatusClass]int{
	resource.ClassBad: 0, resource.ClassWarn: 1, resource.ClassPending: 2, resource.ClassInactive: 3, resource.ClassOK: 4,
}

// compareCells compares by meaning: ages newest first, statuses problems
// first, sizes and counts as numbers, everything else naturally (so
// 10.0.0.2 comes before 10.0.0.11).
func compareCells(col column, a, b resource.Resource) int {
	x, y := col.cell(a), col.cell(b)
	switch {
	case col.title == "AGE":
		return b.Created.Compare(a.Created)
	case col.title == "STATUS": // the status that colours the row (the cell may say "detaching (63d)")
		if c := cmp.Compare(severity[resource.Classify(a.Status)], severity[resource.Classify(b.Status)]); c != 0 {
			return c
		}
	case slices.Contains(statusColumns, col.title):
		if c := cmp.Compare(severity[resource.Classify(x)], severity[resource.Classify(y)]); c != 0 {
			return c
		}
	}
	if fx, ok := number(x); ok {
		if fy, ok := number(y); ok {
			return cmp.Compare(fx, fy)
		}
	}
	return natural(x, y)
}

var numberRe = regexp.MustCompile(`^\s*(-?\d+(?:\.\d+)?)\s*([KMGTP])?i?B?\s*%?\s*$`)

// number parses "20", "20G", "1.5 TiB", "50%".
func number(s string) (float64, bool) {
	m := numberRe.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	f, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, false
	}
	for _, u := range "KMGTP" {
		if m[2] != "" {
			f *= 1024
		}
		if m[2] == string(u) {
			break
		}
	}
	return f, true
}

// natural compares case-insensitively, with runs of digits as numbers.
func natural(a, b string) int {
	a, b = strings.ToLower(a), strings.ToLower(b)
	for a != "" && b != "" {
		da, db := digitsPrefix(a), digitsPrefix(b)
		if da != "" && db != "" {
			na, _ := strconv.ParseUint(strings.TrimLeft(da, "0")+"0", 10, 64)
			nb, _ := strconv.ParseUint(strings.TrimLeft(db, "0")+"0", 10, 64)
			if c := cmp.Compare(na, nb); c != 0 {
				return c
			}
			a, b = a[len(da):], b[len(db):]
			continue
		}
		if a[0] != b[0] {
			return cmp.Compare(a[0], b[0])
		}
		a, b = a[1:], b[1:]
	}
	return cmp.Compare(len(a), len(b))
}

func digitsPrefix(s string) string {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	return s[:i]
}

// sortMenu picks the column to sort by; the current one again reverses.
func (b *browse) sortMenu(m *Model) tea.Cmd {
	t := b.tab()
	var items []menuItem
	for i, c := range columns(t) {
		if i == 9 {
			break
		}
		note := ""
		switch {
		case c.title == t.sortCol && !t.sortDesc:
			note = "↑ now – again for ↓"
		case c.title == t.sortCol:
			note = "↓ now – again for ↑"
		case c.title == "NAME" && t.sortCol == "":
			note = "↑ now"
		}
		items = append(items, menuItem{label: strings.ToLower(c.title), note: note, key: rune('1' + i), run: func() tea.Cmd {
			prev, had := b.selected()
			if t.sortCol == c.title || c.title == "NAME" && t.sortCol == "" {
				t.sortCol, t.sortDesc = c.title, !t.sortDesc
			} else {
				t.sortCol, t.sortDesc = c.title, false
			}
			sortRows(t)
			if had { // the cursor stays on the same resource
				if i := slices.IndexFunc(b.visible(t), func(r resource.Resource) bool { return r.Ref() == prev.Ref() }); i >= 0 {
					t.cursor = i
				}
			}
			return nil
		}})
	}
	return m.open(&menuModal{title: "sort " + strings.ToLower(t.title) + " by", items: items})
}

// headerTitle is a column title with the sort direction.
func headerTitle(t *tab, c column) string {
	switch {
	case c.title != t.sortCol:
		return c.title
	case t.sortDesc:
		return c.title + " ↓"
	}
	return c.title + " ↑"
}
