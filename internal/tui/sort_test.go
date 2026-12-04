package tui

import (
	"slices"
	"testing"
)

func TestNaturalAndNumbers(t *testing.T) {
	ips := []string{"10.0.0.11", "10.0.0.2", "192.168.1.1", "10.0.0.100"}
	slices.SortFunc(ips, natural)
	if want := []string{"10.0.0.2", "10.0.0.11", "10.0.0.100", "192.168.1.1"}; !slices.Equal(ips, want) {
		t.Errorf("IPs: %v", ips)
	}
	names := []string{"web-10", "Web-2", "web-1"}
	slices.SortFunc(names, natural)
	if want := []string{"web-1", "Web-2", "web-10"}; !slices.Equal(names, want) {
		t.Errorf("names: %v", names)
	}
	for in, want := range map[string]float64{"20": 20, "20G": 20 << 30, "1.5 TiB": 1.5 * (1 << 40), "50%": 50} {
		if got, ok := number(in); !ok || got != want {
			t.Errorf("number(%q) = %v, %v", in, got, ok)
		}
	}
	if _, ok := number("ssd"); ok {
		t.Error("ssd is not a number")
	}
}

func TestSortLists(t *testing.T) {
	d := startSized(t, true, 180, 40)
	d.press(":")
	d.typ("vol")
	d.press("enter")
	b := d.m.stack[0].(*browse)
	size := slices.IndexFunc(columns(b.tab()), func(c column) bool { return c.title == "SIZE" })
	sizes := func() (out []string) {
		for _, r := range b.visible(b.tab()) {
			out = append(out, r.Name)
		}
		return out
	}
	d.press("S")
	d.expect("sort volumes by", "1  name  ↑ now", "size")
	d.press(string(rune('1' + size)))
	d.expect("SIZE ↑")
	if got := sizes(); got[0] != "pv-shoot--demo--testing-6b1f0c2e" || got[len(got)-1] != "scratch" {
		t.Errorf("by size: %v", got) // 10 GiB first, 100 GiB last
	}
	d.press("S", string(rune('1'+size))) // again: reversed
	d.expect("SIZE ↓")
	if got := sizes(); got[0] != "scratch" {
		t.Errorf("by size, reversed: %v", got)
	}
	// Status: problems first.
	status := slices.IndexFunc(columns(b.tab()), func(c column) bool { return c.title == "STATUS" })
	d.press("S", string(rune('1'+status)))
	if got := sizes(); got[0] != "stuck-detaching" {
		t.Errorf("by status: %v", got)
	}
}
