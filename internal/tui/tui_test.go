package tui

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	fc "github.com/Wieneo/o9s/internal/fakecloud"
)

// The model is driven directly: messages in, commands run synchronously,
// their results fed back. Spinner ticks are dropped (they never end).

type driver struct {
	t         *testing.T
	m         *Model
	cloud     *fc.Cloud
	budget    int    // messages left for the current keypress: catches loops
	clipboard string // what the last tea.SetClipboard set
}

func start(t *testing.T, admin bool) *driver { return startSized(t, admin, 140, 44) }

func startSized(t *testing.T, admin bool, w, h int) *driver {
	return startWith(t, admin, w, h, Options{})
}

func startWith(t *testing.T, admin bool, w, h int, opts Options) (d *driver) {
	t.Helper()
	f := fc.New(fc.Options{Admin: admin})
	t.Cleanup(f.Close)
	s, err := f.Session(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	d = &driver{t: t, m: New(s, opts), cloud: f}
	d.send(tea.WindowSizeMsg{Width: w, Height: h})
	d.budget = 500
	d.run(d.m.Init())
	d.press("right") // from the sidebar into the server list
	return d
}

func (d *driver) send(msg tea.Msg) {
	_, cmd := d.m.Update(msg)
	d.run(cmd)
}

func (d *driver) run(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	var msg tea.Msg
	select {
	case msg = <-done:
	case <-time.After(10 * time.Second):
		d.t.Fatal("command did not finish")
	}
	switch msg := msg.(type) {
	case nil:
	case tea.BatchMsg:
		for _, c := range msg {
			d.run(c)
		}
	default:
		// Timers that re-arm themselves (spinner, cursor blink) would run
		// forever here; the real program runs them, tests don't need them.
		if p := reflect.TypeOf(msg).PkgPath(); strings.Contains(p, "spinner") || strings.HasSuffix(p, "/cursor") ||
			reflect.TypeOf(msg).Name() == "backgroundColorMsg" {
			return
		}
		if reflect.TypeOf(msg).Name() == "setClipboardMsg" {
			d.clipboard = reflect.ValueOf(msg).String()
			return
		}
		if d.budget--; d.budget < 0 {
			d.t.Fatalf("message loop: %T keeps coming", msg)
		}
		d.send(msg)
	}
}

func (d *driver) press(keys ...string) {
	for _, k := range keys {
		d.budget = 500
		var msg tea.KeyPressMsg
		switch k {
		case "enter":
			msg = tea.KeyPressMsg{Code: tea.KeyEnter}
		case "esc":
			msg = tea.KeyPressMsg{Code: tea.KeyEscape}
		case "tab":
			msg = tea.KeyPressMsg{Code: tea.KeyTab}
		case "down":
			msg = tea.KeyPressMsg{Code: tea.KeyDown}
		case "up":
			msg = tea.KeyPressMsg{Code: tea.KeyUp}
		case "right":
			msg = tea.KeyPressMsg{Code: tea.KeyRight}
		case "left":
			msg = tea.KeyPressMsg{Code: tea.KeyLeft}
		case "shift+tab":
			msg = tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}
		case "space":
			msg = tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}
		case "ctrl+a", "ctrl+d", "ctrl+k", "ctrl+u":
			msg = tea.KeyPressMsg{Code: rune(k[5]), Mod: tea.ModCtrl}
		default:
			r := []rune(k)[0]
			msg = tea.KeyPressMsg{Code: r, Text: k}
		}
		d.send(msg)
	}
}

func (d *driver) typ(s string) {
	for _, r := range s {
		d.press(string(r))
	}
}

func (d *driver) screen() string { return ansi.Strip(d.m.render()) }

func (d *driver) expect(subs ...string) {
	d.t.Helper()
	scr := d.screen()
	for _, s := range subs {
		if !strings.Contains(scr, s) {
			d.t.Fatalf("missing %q on screen:\n%s", s, scr)
		}
	}
}

func (d *driver) expectNot(sub string) {
	d.t.Helper()
	if strings.Contains(d.screen(), sub) {
		d.t.Fatalf("unexpected %q on screen:\n%s", sub, d.screen())
	}
}

func TestColumnsNavigation(t *testing.T) {
	d := startSized(t, true, 180, 40)
	// Sidebar with groups, counts and health dots, and the list – nothing
	// on the right until you ask for it.
	d.expect("COMPUTE", "LOAD BALANCING", "HEALTH", "Orphans", "Servers  4", "db-1", "web-1", "› ")
	d.expectNot("╭─ db-1")
	d.expectNot("POWER")
	for _, gone := range []string{"Flavors", "Images", "Listeners", "Pools", "Health monitors"} {
		d.expectNot(gone) // rarely browsed kinds live in the palette
	}

	// Scrolling does not fetch relations.
	d.press("down", "down") // web-1
	if n := len(d.m.stack[0].(*browse).previews); n != 0 {
		t.Fatalf("relations were fetched while scrolling (%d)", n)
	}

	// → loads the relations and moves into them.
	d.press("right")
	d.expect("Floating IPs  1", "203.0.113.11", "LB pool members", "→ search")

	// Pick data-1, → jumps to it: Volumes list, data-1 selected, its relations open.
	d.press("down", "down", "down", "down", "down")
	d.expect("▌ ● data-1")
	d.press("right")
	d.expect("Volumes  7", "depth 2", "server web-1 › volume data-1", " in-use ", "Snapshots  1", "data-1-nightly")
	// esc returns to web-1 in the server list.
	d.press("esc")
	d.expect("Servers  4", "╭─ web-1 ─")
	d.expectNot("depth 2")

	// Lazy relations are searched on request.
	for i := 0; i < 10; i++ {
		d.press("down")
	}
	d.press("enter")
	d.expect("LB pool members  1")

	// ← back to the list closes the relations column, ← to the sidebar,
	// ↓ picks the next kind.
	d.press("left")
	d.expectNot("╭─ web-1")
	d.press("left", "down")
	d.expect("Networks  3", "private")
	d.expectNot("Flavors")

	// Kinds outside the sidebar are one palette jump away.
	d.press(":")
	d.typ("flav")
	d.press("enter")
	d.expect("MORE", "Flavors  3", "m1.small")
	d.press(":")
	d.typ("img")
	d.press("enter")
	d.expect("Images  2", "ubuntu-24.04")
	d.expectNot("Flavors  3") // the previous extra list made room
}

func TestFilterAndPalette(t *testing.T) {
	d := start(t, true)
	d.press("/")
	d.typ("web")
	d.expect("/ web", "web-1", "web-2")
	d.press("enter")
	d.expect("2 of 4 · filter web")
	d.expectNot("db-1")
	d.press("esc")
	d.expect("3 ok · 1 off")

	d.press(":")
	d.typ("vol")
	d.expect("go to", "Volumes", "Storage", "Find “vol”")
	d.press("enter")
	d.expect("Volumes  7", "stuck-detaching", "detaching (")

	d.press(":")
	d.typ("10.0.0.30")
	d.press("enter")
	d.expect("10.0.0.30  6", "VIP address", "web-lb", "amphora VIP")
}

func TestTreeAndDescribe(t *testing.T) {
	d := start(t, true)
	d.press(":")
	d.typ("lb")
	d.press("enter", "down", "down") // web-lb
	d.press("t")
	d.expect("Relations  ·  lb web-lb", "Listeners", "http-80", "Amphorae  2", "MASTER", "BACKUP", "Load balancers › relations")
	for i := 0; i < 6; i++ {
		d.press("down")
	}
	d.press("enter")
	d.expect("Instance  1", "amphora-"+fc.Amphora1, "Ports  2")
	d.press("d")
	d.expect("Describe  ·  amphora", "loadbalancer_id: "+fc.LBWeb, "relations › describe")
	d.press("esc")
	d.expect("Relations  ·  lb web-lb")
	d.press("esc")
	d.expect("Load balancers  3")
}

func TestOrphansAndNonAdmin(t *testing.T) {
	d := start(t, true)
	d.press(":")
	d.typ("orph")
	d.press("enter")
	d.expect("Orphans  10", "REASON", "unattached floating IP", "stuck in detaching", "amphora's VM no longer exists")

	// Non-admins get no Amphorae entry and a clear message for the relation.
	u := startSized(t, false, 180, 40)
	u.expectNot("Amphorae")
	u.press(":")
	u.typ("lb")
	u.press("enter", "down", "down", "right")
	u.expect("╭─ web-lb", "Amphorae  forbidden – admin only?")
}

func TestNarrowShowsOneColumn(t *testing.T) {
	d := startSized(t, true, 80, 30)
	d.expect("Servers  4", "db-1")
	d.expectNot("╭─ db-1") // relations are off-screen …
	d.press("right")
	d.expect("╭─ db-1", "Flavor  1") // … until you move there (and they load)
	d.expectNot("Servers  4")
}

func TestCopyToast(t *testing.T) {
	d := startSized(t, true, 180, 40)
	d.press("c")
	d.expect("copy · server db-1", "i  ID", "n  name  db-1", "a  address  10.0.0.20", "y  as YAML")
	d.press("enter") // the ID
	d.expect("✓ Copied ID of server db-1")
	if d.clipboard != fc.ServerDB1 {
		t.Errorf("clipboard %q", d.clipboard)
	}
	d.press("down", "down", "c", "a") // web-1: fixed and floating IP
	d.expect("✓ Copied addresses of server web-1")
	if d.clipboard != "10.0.0.11 203.0.113.11" {
		t.Errorf("clipboard %q", d.clipboard)
	}
	d.press("up", "up")
	d.press("t")
	d.expect("Relations  ·  server db-1", "Volumes  1 ")
}

func TestJumpOutsideTheList(t *testing.T) {
	d := startSized(t, true, 180, 40)
	// The MASTER amphora's VM lives in the Octavia service project, so it is
	// not in the (project scoped) server list: the jump gets a list of its own.
	d.press(":")
	d.typ("amp")
	d.press("enter")
	d.expect("Amphorae  3")
	d.press("down", "down", "right") // 9cee… = MASTER
	d.expect("Instance  1", "amphora-"+fc.Amphora1)
	d.press("right")
	d.expect("MORE", "Ports  2", "172.16.0.5", "depth 2", "amphora 9cee7f7f…")
	d.press("esc")
	d.expect("Amphorae  3", "Instance  1")

	// Kinds outside the sidebar open under More: lb → pool.
	d.press(":")
	d.typ("lb")
	d.press("enter", "down", "down", "right") // web-lb
	d.press("down", "right")                  // Pools → web-pool
	d.expect("Pools  1", "web-pool", "Members  2", "Health monitor  1")
}

func TestProjectSwitch(t *testing.T) {
	d := startSized(t, true, 160, 40)
	d.expect("demo · RegionOne · demo", "Servers  4")
	d.press("p")
	d.expect("switch project (2)", "demo", "● current", "service", "Octavia service project")
	d.typ("serv")
	d.expectNot("● current") // demo is filtered out
	d.press("enter")
	d.expect("Now in project service", "demo · RegionOne · service", "Servers  2", "amphora-9cee7f7f")

	// The Projects list (via the palette) switches with → as well.
	d.press(":")
	d.typ("proj")
	d.press("enter")
	d.expect("Projects  2")
	d.press("enter") // demo is first
	d.expect("Now in project demo", "Servers  4")

	// Non-admins see the projects they have a role in.
	u := startSized(t, false, 160, 40)
	u.press("p")
	u.expect("switch project (1)", "● current")
	u.expectNot("service")
}

func TestStartsInTheSidebar(t *testing.T) {
	f := fc.New(fc.Options{Admin: true})
	t.Cleanup(f.Close)
	sess, err := f.Session(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	d := &driver{t: t, m: New(sess, Options{})}
	d.send(tea.WindowSizeMsg{Width: 160, Height: 40})
	d.budget = 500
	d.run(d.m.Init())
	// Servers is selected in the sidebar; the list shows its rows, but none
	// of them is highlighted until you move into it.
	d.expect("▌ Servers", "Servers  4", "db-1", "web-1")
	d.expectNot("▌ ○ db-1")
	d.expectNot("› ")
	d.press("down") // next kind
	d.expect("Networks  3")
	d.press("right")
	d.expect("▌ ● private")
}

func TestDeletePlanAndBulkDelete(t *testing.T) {
	d := startSized(t, true, 180, 44)
	// Orphans: mark the unattached ones and delete them together.
	d.press(":")
	d.typ("orph")
	d.press("enter", "/")
	d.typ("unattached")
	d.press("enter", "ctrl+a")
	d.expect("2 marked", "✓")
	d.press("ctrl+d")
	d.expect("Delete 2 resources (1 fip, 1 volume)?", "Delete 2", "y delete 2", "enter cancel")
	d.press("enter") // dangerous: Cancel is focused
	d.expectNot("Delete 2 resources")
	if calls := d.cloud.Calls(); len(calls) != 0 {
		t.Fatalf("enter deleted something: %v", calls)
	}
	d.press("ctrl+d")
	d.press("y")
	d.expect("Deleting 2 resources (1 fip, 1 volume): done")
	for coll, id := range map[string]string{"floatingips": fc.FIPUnused, "volumes": fc.VolScratch} {
		if _, ok := d.cloud.Get(coll, id); ok {
			t.Errorf("%s %s still exists", coll, id)
		}
	}

	// Router: the plan lists the cleanup steps; confirming runs them.
	d.press(":")
	d.typ("rout")
	d.press("enter", "down") // router1
	d.press("ctrl+d")
	d.expect("delete · router router1", "o9s will do this in order:", "disassociate floating IP 203.0.113.11",
		"remove interface 10.0.0.1 from router router1", "Clean up & delete")
	d.press("tab", "enter")
	d.expect("Deleting router router1: done")
	if _, ok := d.cloud.Get("routers", fc.Router1); ok {
		t.Fatal("router still exists")
	}
}

func TestBlockedDeleteShowsBlockers(t *testing.T) {
	d := startSized(t, true, 180, 44)
	d.press(":")
	d.typ("net")
	d.press("enter") // private
	d.press("ctrl+d")
	d.expect("Blocked – handle these first", "server web-1 – has a port here", "Show blockers")
	d.expectNot("Clean up & delete")
	d.press("tab", "enter")
	d.expect("Blockers", "WHY", "has a port here (10.0.0.11)")
	if calls := d.cloud.Calls(); len(calls) != 0 {
		t.Fatalf("blocked delete changed something: %v", calls)
	}
}

func TestActionMenuAndReadOnly(t *testing.T) {
	d := startSized(t, true, 180, 44)
	d.press("a") // db-1 is SHUTOFF
	d.expect("actions · server db-1", "Start", "Reboot (hard)", "Delete")
	d.expectNot("Stop ")
	d.press("s")
	d.expect("Start server db-1?", "Cancel", "y start", "n cancel")
	d.press("enter") // harmless: the Start button is focused
	d.expect("Starting server db-1: done")
	if got, _ := d.cloud.Get("servers", fc.ServerDB1); got["status"] != "ACTIVE" {
		t.Errorf("db-1 status %v", got["status"])
	}

	ro := startWith(t, true, 180, 44, Options{ReadOnly: true})
	ro.expect("read-only")
	ro.press("ctrl+d")
	ro.expect("a dry run, nothing will be changed", "Close")
	ro.press("enter")
	ro.press("a", "s")
	ro.expect("Read-only mode: start is disabled")
	if calls := ro.cloud.Calls(); len(calls) != 0 {
		t.Fatalf("read-only mode changed something: %v", calls)
	}
}

func TestResetStateQuickPick(t *testing.T) {
	d := startSized(t, true, 180, 44)
	d.press(":")
	d.typ("vol")
	d.press("enter", "G") // stuck-detaching is last
	d.expect("stuck-detaching")
	d.press("a", "r")
	d.expect("Reset state · volume stuck-detaching", "Cinder: stuck in detaching for", "attached to deleted server",
		"a  available / detached  suggested – the server is gone", "i  in-use / attached", "e  error", "o  other…")
	d.press("enter") // the suggestion
	d.expect("Resetting state of volume stuck-detaching: done")
	got, _ := d.cloud.Get("volumes", fc.VolStuck)
	if got["status"] != "available" || len(got["attachments"].([]any)) != 0 {
		t.Errorf("after reset: %v %v", got["status"], got["attachments"])
	}

	// One key per answer; o still opens the full form.
	d.press("g") // data-1
	d.expect("▌ ● data-1")
	d.press("a", "r")
	d.expect("Reset state · volume data-1")
	d.expectNot("suggested") // in-use and attached: nothing to suggest
	d.press("o")
	d.expect("Reset state… (admin): volume data-1", "State")
	d.press("esc")
	d.press("a", "r", "e")
	d.expect("Resetting state of volume data-1: done")
	if got, _ := d.cloud.Get("volumes", fc.VolData); got["status"] != "error" {
		t.Errorf("data-1: %v", got["status"])
	}

	// Snapshots: a stuck delete suggests error, then deleting again.
	d.press(":")
	d.typ("snap")
	d.press("enter", "G", "a", "r") // db-root-before-upgrade, stuck deleting
	d.expect("Reset state · snapshot db-root-before-upgrade", "Cinder: stuck in deleting", "e  error  suggested – then delete it again", "a  available")
}

func TestHealthAndConsole(t *testing.T) {
	d := startSized(t, true, 180, 44)
	d.press(":")
	d.typ("lb")
	d.press("enter", "down", "down", "s") // web-lb
	d.expect("Health  ·  lb web-lb", "1 not ACTIVE/ONLINE", "listener", "http-80", "web-2", "10.0.0.12:80", " ERROR ")
	d.press("esc")
	d.press(":")
	d.typ("srv")
	d.press("enter", "L") // db-1
	d.expect("Console  ·  server db-1", "Started systemd-journald.service", "db-1 login:")
}

func TestConsistency(t *testing.T) {
	d := startSized(t, true, 220, 44)
	d.press(":")
	d.typ("consis")
	d.press("enter")
	d.expect("Consistency  3", "FINDING", "FIX",
		"logs-1", "Cinder: attached to web-1 · Nova: web-1 does not have it", "force detach",
		"scratch", "Nova: attached to web-2 · Cinder: available",
		"stuck-detaching")
	// Findings are real resources: the fix is one action away.
	d.press("/")
	d.typ("logs")
	d.press("enter", "a")
	d.expect("actions · volume logs-1", "Force detach")
	d.press("F")
	d.expect("clear Cinder attachments volume logs-1?")
	d.press("tab", "enter")
	d.expect("volume logs-1: done")
	got, _ := d.cloud.Get("volumes", fc.VolStale)
	if att, _ := got["attachments"].([]any); len(att) != 0 {
		t.Errorf("still attached in Cinder: %v", att)
	}
}

func TestServerHistory(t *testing.T) {
	d := startSized(t, true, 180, 44)
	d.press("G", "up") // web-1 (web-2 is last)
	d.expect("▌ ● web-1")
	d.press("H")
	d.expect("History  ·  server web-1", "4 actions · 1 failed", "reboot", "oncall", "live-migration", "admin (service)", "create", "demo")
	d.press("down", "down", "enter") // the failed migration
	d.expect("compute_live_migration", "compute-03", "Error", "MigrationError: Migration error: memory copy did not converge")
	d.press("esc")

	// Actions show up in the history: start db-1, then look.
	d.press("g", "a", "s", "y")
	d.expect("Starting server db-1: done")
	d.press("H")
	d.expect("History  ·  server db-1", "1 actions", "start", "demo")
	d.press("esc")

	// A deleted server's history, reached through a dangling reference.
	d.press(":")
	d.typ("amph")
	d.press("enter", "/")
	d.typ("STANDALONE") // its VM is gone
	d.press("enter", "right")
	d.expect("Instance  1", "not found")
	d.press("H")
	d.expect("History  ·  server f62353d8…", "2 actions", "delete", "octavia")
}

func TestScansReuseTheSidebarLists(t *testing.T) {
	d := startSized(t, true, 180, 44)
	// The scans ran after the sidebar's lists – and reused them: every kind
	// they look at was listed once.
	d.expect("Orphans           10 ●", "Consistency        3 ●", "Clusters           2")
	for _, coll := range []string{"security_groups", "volumes", "loadbalancers", "floatingips", "routers", "amphorae"} {
		if n := d.cloud.Lists(coll); n != 1 {
			t.Errorf("%s listed %d times, want 1", coll, n)
		}
	}
	// r runs a scan again with fresh lists.
	d.press(":")
	d.typ("consis")
	d.press("enter")
	d.expect("Consistency  3", "logs-1")
	servers := d.cloud.Lists("servers")
	d.press("r")
	d.expect("Consistency  3")
	if d.cloud.Lists("servers") <= servers {
		t.Errorf("refresh did not list servers again: %d → %d", servers, d.cloud.Lists("servers"))
	}
	// Scans are not on the auto-refresh timer. (The tick's command is not
	// run: it would re-arm the timer forever.)
	b := d.m.stack[0].(*browse)
	_ = b.update(d.m, refreshTick{})
	if b.tab().loading {
		t.Error("the auto-refresh re-ran the scan")
	}
}

func TestJumpPathCollapses(t *testing.T) {
	d := startSized(t, true, 180, 40)
	jump := func() {
		d.press("g", "down", "down", "right") // web-1's relations
		d.press("down", "down", "down", "down", "down")
		d.expect("▌ ● data-1")
		d.press("right")
		d.expect("depth 2", "server web-1 › volume data-1")
	}
	jump()
	// ← and → on the same resource keep the path.
	d.press("left")
	d.expect("depth 2")
	d.press("right")
	d.expect("depth 2")
	// Selecting another volume collapses it.
	d.press("left", "down")
	d.expectNot("depth 2")
	d.press("esc") // nothing to go back to
	d.expect("Volumes  7")

	// So does picking another kind in the sidebar.
	d.press(":")
	d.typ("srv")
	d.press("enter")
	jump()
	d.press("left", "left", "down")
	d.expectNot("depth 2")
}

// relTo moves the relations cursor to the item labelled name.
func (d *driver) relTo(name string) {
	d.t.Helper()
	b := d.m.stack[0].(*browse)
	for range 40 {
		if es := b.relEntries(); b.relCur < len(es) && es[b.relCur].item != nil && label(*es[b.relCur].item) == name {
			return
		}
		d.press("down")
	}
	d.t.Fatalf("relation %q not found:\n%s", name, d.screen())
}

func TestNoCircles(t *testing.T) {
	d := startSized(t, true, 180, 40)
	d.press(":")
	d.typ("rout")
	d.press("enter", "down", "right") // router1's relations
	d.relTo("private-subnet")
	d.press("right")
	d.expect("depth 2", "router router1 › subnet private-subnet", "router1  ↩ back")
	// Following the router again goes back to it instead of going round.
	d.relTo("router1")
	d.press("right")
	d.expect("Routers  3", "╭─ router1 ─")
	d.expectNot("depth")
	d.expectNot("↩ back")

	// Two steps up the path: router → subnet → network → router.
	d.relTo("private-subnet")
	d.press("right")
	d.relTo("private")
	d.press("right")
	d.expect("depth 3", "router router1 › subnet private-subnet › network private")
	d.relTo("router1")
	d.press("right")
	d.expect("╭─ router1 ─")
	d.expectNot("depth")

	// The tree shows ancestors without expanding them again.
	d.press("left", "t")
	d.expect("Relations  ·  router router1", "subnet private-subnet")
	tr := d.m.top().(*treeScreen)
	var sub *tnode
	walk(tr.root, func(n *tnode) {
		if n.res != nil && n.res.ID == fc.SubPrivate && sub == nil {
			sub = n
		}
	})
	d.budget = 500
	d.run(tr.expand(d.m, sub))
	d.expect("router router1  ↩ above")
	walk(sub, func(n *tnode) {
		if n.res != nil && n.res.ID == fc.Router1 && (!n.above || expandable(n)) {
			t.Error("router1 under its own subnet is expandable again")
		}
	})
}

func TestConsoleTail(t *testing.T) {
	d := startSized(t, true, 160, 30)
	d.press("L") // db-1
	d.expect("Console  ·  server db-1", "● live", "heartbeat 1")
	d.press("r") // what the tail's timer does every few seconds
	d.expect("● live", "heartbeat 2")
	// Pause: new output is counted, not scrolled into view.
	d.press("f")
	d.expect("⏸ paused", "G or f to follow")
	d.press("r")
	d.expect("↓ 1 new line")
	d.press("r")
	d.expect("↓ 2 new lines")
	d.press("G")
	d.expect("● live", "heartbeat 4")
	d.expectNot("new line")
}

func TestKindKeysInHelpLine(t *testing.T) {
	d := startSized(t, true, 160, 30)
	help := func() string { // the bottom line
		lines := strings.Split(strings.TrimRight(d.screen(), "\n "), "\n")
		return lines[len(lines)-1]
	}
	if h := help(); !strings.Contains(h, "L console log") || !strings.Contains(h, "H history") {
		t.Errorf("server hovered, help line lacks L/H: %q", h)
	}
	d.press(":")
	d.typ("lb")
	d.press("enter")
	if h := help(); !strings.Contains(h, "s LB health") || strings.Contains(h, "console log") {
		t.Errorf("load balancer hovered: %q", h)
	}
	// Marked rows: what can be done with all of them.
	d.press("space", "space")
	if h := help(); !strings.Contains(h, "actions for 2 marked") || !strings.Contains(h, "delete 2 marked") || !strings.Contains(h, "esc clear marks") {
		t.Errorf("marked rows: %q", h)
	}
	d.press("esc")
	// A dangling reference: no actions, describe or delete – but a deleted
	// server still has its history.
	d.press(":")
	d.typ("amph")
	d.press("enter", "/")
	d.typ("STANDALONE")
	d.press("enter", "right")
	d.expect("not found")
	h := help()
	if !strings.Contains(h, "H history") || strings.Contains(h, "actions") || strings.Contains(h, "describe") || strings.Contains(h, "L console") {
		t.Errorf("missing server: %q", h)
	}
	// Narrow terminals keep "? more".
	n := startSized(t, true, 70, 30)
	lines := strings.Split(strings.TrimRight(n.screen(), "\n "), "\n")
	if last := lines[len(lines)-1]; !strings.Contains(last, "? more") || strings.Contains(last, "…") {
		t.Errorf("narrow help line: %q", last)
	}
}

func TestSidebarWraps(t *testing.T) {
	d := startSized(t, true, 160, 40)
	d.press("left") // the sidebar, on Servers – its first entry
	d.expect("▌ Servers")
	d.press("up")
	d.expect("▌ Consistency")
	d.press("down")
	d.expect("▌ Servers")
}

func TestErrorsCanBeRead(t *testing.T) {
	d := startSized(t, true, 160, 40)
	msg := "Cannot 'start' instance db-1 while it is in task_state powering-on: an earlier start is still running on compute-07"
	d.cloud.Fail("POST", "/action", 409, msg)
	d.press("a", "s", "enter") // start db-1
	// The toast wraps instead of cutting, and stays until dismissed.
	d.expect("Starting server db-1: 1 failed", "db-1: HTTP 409", "still running on", "x dismiss · ! details")
	d.press("x")
	d.expectNot("x dismiss")
	// ! has the whole story, including the request ID for the service logs;
	// opening it counts as read.
	d.press("!")
	d.expect("Messages", msg, "HTTP 409 Conflict · POST", "/servers/"+fc.ServerDB1+"/action", "request ID req-")
	d.press("esc")
	d.expectNot("x dismiss")

	// A list that cannot be loaded says why, in full.
	d.cloud.Fail("GET", "/routers", 503, "Neutron server is temporarily unavailable, try again later")
	d.press(":")
	d.typ("rout")
	d.press("enter", "r")
	d.expect("Routers could not be loaded", "Neutron server is temporarily unavailable", "HTTP 503", "r tries again")
}

func TestVolumeSetQuickPick(t *testing.T) {
	d := startSized(t, true, 180, 44)
	d.press(":")
	d.typ("vol")
	d.press("enter", "g", "a", "e") // data-1
	d.expect("Set properties · volume data-1", "20 GiB · ssd · not bootable · read-write",
		"n  name…", "s  size…  now 20 GiB, can only grow", "t  type…", "b  make bootable", "r  make read-only", "o  all fields…")
	d.press("s")
	d.expect("Size in GiB", "20")
	d.press("ctrl+u")
	d.typ("30")
	d.press("enter")
	d.expect("Updating volume data-1: done")
	if got, _ := d.cloud.Get("volumes", fc.VolData); fmt.Sprint(got["size"]) != "30" || got["name"] != "data-1" {
		t.Errorf("after set: size %v name %v", got["size"], got["name"])
	}
	// Toggles apply at once.
	d.press("a", "e", "b")
	d.expect("Updating volume data-1: done")
	if got, _ := d.cloud.Get("volumes", fc.VolData); got["bootable"] != "true" {
		t.Errorf("bootable: %v", got["bootable"])
	}
}

func TestDescribeSearch(t *testing.T) {
	d := startSized(t, true, 160, 40)
	d.press("down", "down", "d") // web-1
	d.expect("Describe  ·  server web-1", "/ search")
	d.press("/")
	d.typ("addr")
	d.expect("match 1/3") // searches as you type: addresses, and addr twice
	d.press("enter")
	d.expect("match 1/3 for “addr” · n next · N previous", "▌ ")
	d.press("n", "n")
	d.expect("match 3/3")
	d.press("n") // wraps around
	d.expect("match 1/3")
	d.press("N")
	d.expect("match 3/3")
	d.press("esc") // clears the search …
	d.expectNot("match")
	d.press("esc") // … and then goes back
	d.expect("Servers  4")
	// No match says so.
	d.press("d", "/")
	d.typ("no-such-thing")
	d.press("enter")
	d.expect("no match for “no-such-thing”")
}

func TestPasteAndQBack(t *testing.T) {
	d := start(t, true)
	// Paste into the filter.
	d.press("/")
	d.send(tea.PasteMsg{Content: "web"})
	d.expect("/ web", "web-1", "web-2")
	d.press("esc")

	// Paste into the go-to palette.
	d.press(":")
	d.send(tea.PasteMsg{Content: "vol"})
	d.expect("go to", "Volumes", "Find “vol”")
	d.press("enter")
	d.expect("Volumes  7", "stuck-detaching")

	// Paste into the describe search.
	d.press(":")
	d.typ("serv")
	d.press("enter")
	d.press("down", "down", "d", "/")
	d.send(tea.PasteMsg{Content: "addr"})
	d.expect("match 1/3")
	d.press("esc", "esc")

	// q closes the current view, it does not quit the program.
	d.press("d")
	d.expect("Describe  ·  server web-1")
	d.press("q")
	d.expect("Servers  4")
	// At the root, q does nothing in particular — and no quit.
	d.budget = 500
	_, cmd := d.m.Update(tea.KeyPressMsg{Code: 'q', Text: "q"})
	if cmd != nil {
		if _, ok := cmd().(tea.QuitMsg); ok {
			t.Fatal("q at the root quits the program")
		}
	}
}
