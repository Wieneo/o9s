package ui

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	fc "github.com/Wieneo/o9s/internal/fakecloud"
)

type harness struct {
	t      *testing.T
	app    *App
	screen tcell.SimulationScreen
	cloud  *fc.Cloud

	mu     sync.Mutex
	copied string
}

func start(t *testing.T, admin, readOnly bool, command string) *harness {
	t.Helper()
	f := fc.New(fc.Options{Admin: admin})
	t.Cleanup(f.Close)
	sess, err := f.Session(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, cloud: f}
	h.app = New(sess, Options{
		ReadOnly: readOnly,
		Refresh:  time.Hour,
		Start:    command,
		Version:  "test",
		Clipboard: func(s string) error {
			h.mu.Lock()
			h.copied = s
			h.mu.Unlock()
			return nil
		},
	})
	h.screen = tcell.NewSimulationScreen("UTF-8")
	h.app.SetScreen(h.screen)
	h.screen.SetSize(170, 50)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = h.app.Run()
	}()
	t.Cleanup(func() {
		h.app.Stop()
		<-done
	})
	return h
}

// text snapshots the simulated screen. tcell hands out its internal buffer,
// so the copy is made on the UI goroutine, which is also the one drawing.
func (h *harness) text() string {
	got := make(chan []tcell.SimCell, 1)
	var w int
	h.app.QueueUpdate(func() {
		cells, width, _ := h.screen.GetContents()
		w = width
		got <- slices.Clone(cells)
	})
	var cells []tcell.SimCell
	select {
	case cells = <-got:
	case <-time.After(5 * time.Second):
		h.t.Fatal("UI goroutine did not respond")
	}
	var b strings.Builder
	for i, c := range cells {
		if len(c.Runes) > 0 {
			b.WriteRune(c.Runes[0])
		} else {
			b.WriteRune(' ')
		}
		if (i+1)%w == 0 {
			b.WriteRune('\n')
		}
	}
	return b.String()
}

// waitFor polls the screen until all substrings are visible.
func (h *harness) waitFor(subs ...string) {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		txt := h.text()
		missing := slices.DeleteFunc(slices.Clone(subs), func(s string) bool { return strings.Contains(txt, s) })
		if len(missing) == 0 {
			return
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out waiting for %q on screen:\n%s", missing, txt)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (h *harness) waitGone(sub string) {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for strings.Contains(h.text(), sub) {
		if time.Now().After(deadline) {
			h.t.Fatalf("%q still on screen:\n%s", sub, h.text())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (h *harness) key(k tcell.Key) {
	h.screen.InjectKey(k, 0, tcell.ModNone)
	h.sync()
}

func (h *harness) typ(s string) {
	for _, r := range s {
		h.screen.InjectKey(tcell.KeyRune, r, tcell.ModNone)
	}
	h.sync()
}

// sync waits until the UI goroutine processed everything queued so far.
func (h *harness) sync() {
	time.Sleep(30 * time.Millisecond)
	h.onUI(func() {})
}

func (h *harness) onUI(fn func()) {
	done := make(chan struct{})
	h.app.QueueUpdateDraw(func() {
		fn()
		close(done)
	})
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		h.t.Fatal("UI goroutine did not respond")
	}
}

// selectTreeNode moves the tree cursor to the first node containing text.
func (h *harness) selectTreeNode(text string) {
	h.t.Helper()
	var found bool
	h.onUI(func() {
		tv, ok := h.app.top().(*treeView)
		if !ok {
			return
		}
		tv.GetRoot().Walk(func(n, _ *tview.TreeNode) bool {
			if !found && strings.Contains(n.GetText(), text) {
				tv.SetCurrentNode(n)
				found = true
			}
			return !found
		})
	})
	if !found {
		h.t.Fatalf("no tree node containing %q:\n%s", text, h.text())
	}
}

func (h *harness) mutations() []fc.Call {
	return h.cloud.Calls()
}

// --- tests ---------------------------------------------------------------------------

func TestLoadBalancerRelationsTree(t *testing.T) {
	h := start(t, true, false, "lb web")
	h.waitFor("loadbalancers(demo)[1]", "web-lb", "10.0.0.30", "ACTIVE", "ONLINE")

	h.key(tcell.KeyEnter)
	h.waitFor("relations", "Listeners (1)", "http-80", "Pools (1)", "Amphorae (2)", "MASTER", "BACKUP", "VIP port (1)", "Floating IPs (1)", "203.0.113.30")
	if strings.Contains(h.text(), "VIP security groups") {
		t.Error("empty relation groups should be hidden by default")
	}

	// LB → amphora → compute instance → its ports.
	h.selectTreeNode("MASTER")
	h.key(tcell.KeyEnter)
	h.waitFor("Instance (1)", "amphora-"+fc.Amphora1, "Ports (2)", "Image (1)", "amphora-x64-haproxy")
	h.selectTreeNode("amphora-" + fc.Amphora1)
	h.key(tcell.KeyEnter)
	h.waitFor("172.16.0.5", "lb-mgmt-net", "LB pool members", "expand to search")

	// "e" reveals empty relations, e.g. the LB's VIP security groups.
	h.typ("e")
	h.selectTreeNode("VIP security groups")
	h.waitFor("VIP security groups", "(none)")
}

func TestOpenRelationGroupAsTable(t *testing.T) {
	h := start(t, true, false, "lb web")
	h.waitFor("web-lb")
	h.key(tcell.KeyEnter)
	h.waitFor("Amphorae (2)")
	h.selectTreeNode("Amphorae")
	h.typ("o")
	h.waitFor("lb web-lb › amphorae[2]", "LB NETWORK IP", "172.16.0.5", "172.16.0.6")
	h.waitFor("loadbalancers", "relations") // breadcrumbs

	h.key(tcell.KeyEscape)
	h.waitFor("Amphorae (2)")
	h.key(tcell.KeyEscape)
	h.waitFor("loadbalancers(demo)[1]")
}

func TestDanglingInstanceShownAsNotFound(t *testing.T) {
	h := start(t, true, false, "amphorae")
	h.waitFor("amphorae[3]", "STANDALONE")
	h.typ("/")
	h.typ("STANDALONE")
	h.key(tcell.KeyEnter)
	h.waitFor("amphorae[1]")
	h.key(tcell.KeyEnter)
	h.waitFor("Instance (1)", fc.ServerGone, "not found (dangling reference)")
}

func TestNonAdminSeesForbiddenAmphorae(t *testing.T) {
	h := start(t, false, false, "lb web")
	h.waitFor("web-lb")
	h.key(tcell.KeyEnter)
	h.waitFor("Amphorae", "forbidden", "admin only?", "Listeners (1)")
}

func TestDeleteNeedsConfirmation(t *testing.T) {
	h := start(t, true, false, "fip 203.0.113.50")
	h.waitFor("floatingips(demo)[1]", "203.0.113.50")

	// Cancel is focused by default.
	h.key(tcell.KeyCtrlD)
	h.waitFor("Delete", "Cancel", "fip 203.0.113.50")
	h.key(tcell.KeyEnter)
	h.waitGone("Cancel")
	if calls := h.mutations(); len(calls) != 0 {
		t.Fatalf("cancelled delete still sent requests: %v", calls)
	}

	h.key(tcell.KeyCtrlD)
	h.waitFor("Cancel", "Nothing else depends on it")
	h.key(tcell.KeyTab)
	h.key(tcell.KeyEnter)
	h.waitFor("deleting fip 203.0.113.50: done")
	calls := h.mutations()
	if len(calls) != 1 || calls[0].Method != "DELETE" || !strings.HasSuffix(calls[0].Path, "/floatingips/"+fc.FIPUnused) {
		t.Fatalf("unexpected calls: %v", calls)
	}
	h.waitFor("floatingips(demo)[0]", "nothing matches the filter")
}

func TestActionsMenuAndReadOnly(t *testing.T) {
	h := start(t, true, false, "srv db-1")
	h.waitFor("db-1", "SHUTOFF")
	h.typ("a")
	h.waitFor("actions", "Start", "Reboot (hard)", "Delete")
	if strings.Contains(h.text(), "Stop ") {
		t.Error("stop must not be offered for a SHUTOFF server")
	}
	h.typ("s") // shortcut for Start
	h.waitFor("Cancel")
	h.key(tcell.KeyTab)
	h.key(tcell.KeyEnter)
	h.waitFor("Starting server db-1: done")
	h.waitFor("ACTIVE")

	ro := start(t, true, true, "srv web-1")
	ro.waitFor("web-1", "read-only")
	// Read-only mode turns delete into a dry run that shows the plan.
	ro.key(tcell.KeyCtrlD)
	ro.waitFor("dry run", "Close", "Floating IPs (1): 203.0.113.11 – are disassociated")
	ro.key(tcell.KeyEnter)
	ro.waitGone("dry run")
	if calls := ro.mutations(); len(calls) != 0 {
		t.Fatalf("read-only mode sent requests: %v", calls)
	}
}

func TestDescribeLogsCopy(t *testing.T) {
	h := start(t, true, false, "srv web-1")
	h.waitFor("web-1", "ubuntu-24.04", "m1.small")
	h.typ("d")
	h.waitFor("describe", "OS-EXT-AZ:availability_zone: nova", "original_name: m1.small")
	h.key(tcell.KeyEscape)
	h.typ("l")
	h.waitFor("console", "Started systemd-journald.service", "web-1 login:")
	if strings.Contains(h.text(), "\x1b") {
		t.Error("ANSI escapes leaked into the console view")
	}
	h.key(tcell.KeyEscape)
	h.typ("c")
	h.waitFor("copied " + fc.ServerWeb1)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.copied != fc.ServerWeb1 {
		t.Errorf("clipboard = %q", h.copied)
	}
}

func TestCommandsAndAllProjects(t *testing.T) {
	h := start(t, true, false, "servers")
	h.waitFor("servers(demo)[4]", "web-1", "web-2", "db-1", "demo/testing node (worker-z1)")

	h.typ("0")
	h.waitFor("servers(all)[6]", "PROJECT", "service", "amphora-"+fc.Amphora1)
	h.typ("0")
	h.waitFor("servers(demo)[4]")

	h.typ(":")
	h.typ("vol")
	h.key(tcell.KeyEnter)
	h.waitFor("volumes(demo)[6]", "data-1", "web-1:/dev/vdb", "db-1:/dev/vda", "demo/testing pvc monitoring/prometheus-db")

	h.typ(":")
	h.typ("nope")
	h.key(tcell.KeyEnter)
	h.waitFor(`unknown resource "nope"`)

	h.typ("?")
	h.waitFor("RELATIONS TREE", ":orphans", "multi-select")
	h.key(tcell.KeyEscape)
	h.waitGone("RELATIONS TREE")
}

func TestSwitchProject(t *testing.T) {
	h := start(t, true, false, "projects")
	h.waitFor("projects[2]", "service", "demo")
	h.typ("/")
	h.typ("service")
	h.key(tcell.KeyEnter)
	h.key(tcell.KeyEnter)
	h.waitFor("now in project service", "servers(service)[2]")
}

func TestDeletePlanCleansUpRouter(t *testing.T) {
	h := start(t, true, false, "routers router1")
	h.waitFor("routers(demo)[1]", "router1")
	h.key(tcell.KeyCtrlD)
	h.waitFor("o9s will do this in order", "disassociate floating IP 203.0.113.11", "remove interface 10.0.0.1 from router router1",
		"Clean up & delete", "lose their route to the outside")
	h.key(tcell.KeyTab)
	h.key(tcell.KeyEnter)
	h.waitFor("deleting router router1: done")
	if _, ok := h.cloud.Get("routers", fc.Router1); ok {
		t.Fatal("router still exists")
	}
	h.waitFor("routers(demo)[0]")
}

func TestBlockedDeleteShowsBlockers(t *testing.T) {
	h := start(t, true, false, "networks private")
	h.waitFor("networks(demo)[1]")
	h.key(tcell.KeyCtrlD)
	h.waitFor("Blocked – handle these first", "server web-1 – has a port here", "lb web-lb", "Show blockers")
	h.key(tcell.KeyTab)
	h.key(tcell.KeyEnter)
	h.waitFor("blockers[", "WHY", "has a port here (10.0.0.11)")
	if calls := h.mutations(); len(calls) != 0 {
		t.Fatalf("blocked delete sent requests: %v", calls)
	}
}

func TestMultiSelectBulkDeleteOrphans(t *testing.T) {
	h := start(t, true, false, "orphans")
	h.waitFor("orphans(demo)[10]", "REASON", "unattached floating IP", "demo/old-cluster", "router without interfaces", "amphora's VM no longer exists",
		"stuck in detaching", "stuck in deleting")
	h.typ("/")
	h.typ("unattached")
	h.key(tcell.KeyEnter)
	h.waitFor("orphans(demo)[2]")
	h.key(tcell.KeyCtrlA)
	h.waitFor("2 marked")
	h.key(tcell.KeyCtrlD)
	h.waitFor("Delete 2 resources (1 fip, 1 volume)?", "Delete 2")
	h.key(tcell.KeyTab)
	h.key(tcell.KeyEnter)
	h.waitFor("deleting 2 resources: done")
	for coll, id := range map[string]string{"floatingips": fc.FIPUnused, "volumes": fc.VolScratch} {
		if _, ok := h.cloud.Get(coll, id); ok {
			t.Errorf("%s %s still exists", coll, id)
		}
	}

	// Space toggles single marks; esc clears them before anything else.
	h.key(tcell.KeyEscape) // clear filter
	h.waitFor("orphans(demo)[8]")
	h.typ(" ")
	h.waitFor("1 marked", "✓")
	h.key(tcell.KeyEscape)
	h.waitGone("1 marked")
}

func TestFindByIPCommand(t *testing.T) {
	h := start(t, true, false, "servers")
	h.waitFor("web-1")
	h.typ(":")
	h.typ("10.0.0.30")
	h.key(tcell.KeyEnter)
	h.waitFor("find 10.0.0.30", "MATCH", "VIP address", "web-lb", "amphora VIP", "fixed IP behind floating IP", "subnet containing the address")
}

func TestLoadBalancerStatusView(t *testing.T) {
	h := start(t, true, false, "lb web")
	h.waitFor("web-lb")
	h.typ("s")
	h.waitFor("health", "listener http-80", "pool web-pool", "monitor", "web-2", "10.0.0.12:80", "ACTIVE/ERROR", "1 not ACTIVE/ONLINE")
	h.key(tcell.KeyEscape)
	h.waitFor("loadbalancers(demo)[1]")
}

func TestClustersView(t *testing.T) {
	h := start(t, true, false, "lb")
	h.waitFor("K8S", "demo/testing svc ingress/nginx")
	h.typ(":")
	h.typ("clusters")
	h.key(tcell.KeyEnter)
	h.waitFor("clusters(demo)[2]", fc.Shoot, "ACTIVE", fc.ShootGone, "ORPHANED", "ingress/nginx")
	h.typ("/")
	h.typ("testing")
	h.key(tcell.KeyEnter)
	h.key(tcell.KeyEnter)
	h.waitFor("relations", "Nodes (1)", "worker-z1", "Load balancers (1)", "Volumes (2)", "Routers (1)")
}

func TestResetStuckVolumeViaForm(t *testing.T) {
	h := start(t, true, false, "volumes stuck")
	h.waitFor("volumes(demo)[1]", "detaching (")
	h.typ("a")
	h.waitFor("Set properties… (volume set)", "Reset state… (admin)", "Force detach (admin)", "Force delete (admin)")
	h.typ("r")
	h.waitFor("Reset state… (admin): volume stuck-detaching", "Cinder's database record", "Attached to deleted server", "State         available", "Attach status detached")
	h.key(tcell.KeyTab) // attach status
	h.key(tcell.KeyTab) // Cancel
	h.key(tcell.KeyTab) // Apply
	h.key(tcell.KeyEnter)
	h.waitFor("Resetting state of volume stuck-detaching: done")
	got, _ := h.cloud.Get("volumes", fc.VolStuck)
	if got["status"] != "available" || len(got["attachments"].([]any)) != 0 {
		t.Errorf("after reset: status %v attachments %v", got["status"], got["attachments"])
	}
}

func TestBulkActionsHideSingleOnes(t *testing.T) {
	h := start(t, true, false, "volumes")
	h.waitFor("volumes(demo)[6]")
	h.key(tcell.KeyCtrlA)
	h.waitFor("6 marked")
	h.typ("a")
	h.waitFor("Reset state… (admin) (6)", "Force delete (admin) – regardless of state (6)")
	if strings.Contains(h.text(), "Set properties") {
		t.Error("single-resource form offered for 6 volumes")
	}
}

func TestHintsFollowSelection(t *testing.T) {
	h := start(t, true, false, "lb web")
	h.waitFor("web-lb")
	h.key(tcell.KeyEnter)
	h.waitFor("Amphorae (2)", "<s> LB health")
	h.key(tcell.KeyDown) // to the "Listeners" group
	h.waitGone("<s> LB health")
	h.selectTreeNode("MASTER")
	h.key(tcell.KeyEnter)
	h.waitFor("Instance (1)")
	h.selectTreeNode("Instance")
	h.key(tcell.KeyDown) // to the amphora's server
	h.waitFor("<l> console log")
}
