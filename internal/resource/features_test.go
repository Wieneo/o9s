package resource_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Wieneo/o9s/internal/cloud"
	fc "github.com/Wieneo/o9s/internal/fakecloud"
	"github.com/Wieneo/o9s/internal/resource"
)

func notes(rs []resource.Resource) map[string]string {
	m := map[string]string{}
	for _, r := range rs {
		m[r.ID] = r.Note
	}
	return m
}

func TestFindByIP(t *testing.T) {
	_, s := setup(t, true)
	ctx := context.Background()

	res, err := resource.Find(ctx, s, "10.0.0.30")
	if err != nil {
		t.Fatal(err)
	}
	n := notes(res)
	if !strings.HasPrefix(n[fc.LBWeb], "VIP address") || n[fc.PortVIP] != "fixed IP of port" || n[fc.FIPVIP] != "fixed IP behind floating IP" ||
		n[fc.Amphora1] != "amphora VIP" || n[fc.SubPrivate] != "subnet containing the address" {
		t.Errorf("find 10.0.0.30: %v", n)
	}

	res, _ = resource.Find(ctx, s, "172.16.0.6")
	if notes(res)[fc.Amphora2] != "amphora management IP" {
		t.Errorf("find amphora mgmt ip: %v", notes(res))
	}
	res, _ = resource.Find(ctx, s, "203.0.113.2")
	if notes(res)[fc.Router1] != "router gateway IP" {
		t.Errorf("find router gw ip: %v", notes(res))
	}
	res, _ = resource.Find(ctx, s, "203.0.113.11")
	if notes(res)[fc.FIPWeb1] != "floating IP" {
		t.Errorf("find fip: %v", notes(res))
	}
	// A server's fixed IP finds the port and the server itself.
	res, _ = resource.Find(ctx, s, "10.0.0.11")
	if n := notes(res); n[fc.PortWeb1] != "fixed IP of port" || n[fc.ServerWeb1] != "has this IP (compute:nova)" {
		t.Errorf("find server ip: %v", n)
	}

	// Non-admins get results without amphorae and without errors.
	_, user := setup(t, false)
	res, err = resource.Find(ctx, user, "10.0.0.30")
	if err != nil || !strings.HasPrefix(notes(res)[fc.LBWeb], "VIP address") {
		t.Errorf("non-admin find: %v %v", notes(res), err)
	}
}

func TestFindByIDMACAndText(t *testing.T) {
	_, s := setup(t, true)
	ctx := context.Background()
	res, err := resource.Find(ctx, s, fc.Amphora3)
	if err != nil || len(res) != 1 || res[0].Kind != resource.KindAmphora {
		t.Fatalf("find by amphora id: %+v %v", res, err)
	}
	web1, _ := resource.Find(ctx, s, fc.ServerWeb1)
	if len(web1) != 1 || web1[0].Kind != resource.KindServer {
		t.Fatalf("find by server id: %+v", web1)
	}
	port := get(t, s, resource.KindPort, fc.PortWeb1)
	mac := port.Cells[slices.Index(resource.SpecFor(resource.KindPort).Columns, "MAC")]
	res, _ = resource.Find(ctx, s, strings.ToUpper(mac))
	expectIDs(t, "find by MAC", res, fc.PortWeb1)

	res, _ = resource.Find(ctx, s, "nginx")
	expectIDs(t, "find text nginx (LB name + FIP description)", res, fc.LBShoot, fc.FIPShootLB)

	if !resource.LooksLikeID("10.0.0.1") || !resource.LooksLikeID(fc.ServerWeb1) || resource.LooksLikeID("servers") {
		t.Error("LooksLikeID")
	}
}

func TestOrphans(t *testing.T) {
	_, s := setup(t, true)
	res, err := resource.Orphans(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	n := notes(res)
	want := map[string]string{
		fc.FIPUnused:      "unattached floating IP",
		fc.VolScratch:     "unattached volume",
		fc.PortOrphan:     "port without device",
		fc.PortGoneServer: "port of a deleted server",
		fc.SGUnused:       "security group not used",
		fc.RouterIdle:     "router without interfaces",
		fc.LBBroken:       "provisioning ERROR",
		fc.Amphora3:       "VM no longer exists",
		fc.VolStuck:       "stuck in detaching for",
		fc.SnapStuck:      "stuck in deleting for",
	}
	for id, sub := range want {
		if !strings.Contains(n[id], sub) {
			t.Errorf("orphan %s: note %q, want it to contain %q", id, n[id], sub)
		}
	}
	if !strings.Contains(n[fc.VolStuck], "attached to deleted server") {
		t.Errorf("stale attachment not reported: %q", n[fc.VolStuck])
	}
	if !strings.Contains(n[fc.VolScratch], "web-2 still lists it as attached") {
		t.Errorf("Nova/Cinder mismatch not reported: %q", n[fc.VolScratch])
	}
	if !strings.Contains(n[fc.FIPUnused], "demo/old-cluster") {
		t.Errorf("FIP of a deleted shoot should mention it: %q", n[fc.FIPUnused])
	}
	for _, healthy := range []string{fc.FIPWeb1, fc.FIPShootLB, fc.SGWeb, fc.SGDefault, fc.Router1, fc.LBWeb, fc.VolData, fc.VolPVC, fc.Amphora1} {
		if note, ok := n[healthy]; ok {
			t.Errorf("%s wrongly reported: %s", healthy, note)
		}
	}
	if len(res) != len(want) {
		t.Errorf("got %d orphans, want %d: %v", len(res), len(want), n)
	}

	// Non-admin: no amphora checks, no errors.
	_, user := setup(t, false)
	res, err = resource.Orphans(context.Background(), user)
	if err != nil || notes(res)[fc.Amphora3] != "" || notes(res)[fc.FIPUnused] == "" {
		t.Errorf("non-admin orphans: %v %v", notes(res), err)
	}
}

func TestKubernetesAwareness(t *testing.T) {
	_, s := setup(t, true)
	labels := map[string]string{
		fc.ServerNode:  "demo/testing node (worker-z1)",
		fc.VolPVC:      "demo/testing pvc monitoring/prometheus-db",
		fc.VolNodeRoot: "demo/testing node disk",
		fc.LBShoot:     "demo/testing svc ingress/nginx",
		fc.FIPShootLB:  "demo/testing svc ingress/nginx",
		fc.FIPUnused:   "demo/old-cluster svc default/old-app",
		fc.NetShoot:    "demo/testing infra",
		fc.PortNode:    "demo/testing node port",
		fc.ServerWeb1:  "",
	}
	kinds := map[string]resource.Kind{fc.ServerNode: resource.KindServer, fc.VolPVC: resource.KindVolume, fc.VolNodeRoot: resource.KindVolume,
		fc.LBShoot: resource.KindLoadBalancer, fc.FIPShootLB: resource.KindFloatingIP, fc.FIPUnused: resource.KindFloatingIP,
		fc.NetShoot: resource.KindNetwork, fc.PortNode: resource.KindPort, fc.ServerWeb1: resource.KindServer}
	for id, want := range labels {
		if got := resource.K8sLabel(get(t, s, kinds[id], id)); got != want {
			t.Errorf("%s %s: label %q, want %q", kinds[id], id, got, want)
		}
	}

	clusters, err := resource.SpecFor(resource.KindCluster).List(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	status := map[string]string{}
	for _, c := range clusters {
		status[c.ID] = c.Status
	}
	if status[fc.Shoot] != "ACTIVE" || status[fc.ShootGone] != "ORPHANED" || len(status) != 2 {
		t.Errorf("clusters: %v", status)
	}
	shoot := get(t, s, resource.KindCluster, fc.Shoot)
	expectIDs(t, "cluster nodes", mustEdge(t, s, shoot, "Nodes"), fc.ServerNode)
	expectIDs(t, "cluster lbs", mustEdge(t, s, shoot, "Load balancers"), fc.LBShoot)
	expectIDs(t, "cluster volumes", mustEdge(t, s, shoot, "Volumes"), fc.VolNodeRoot, fc.VolPVC)
	expectIDs(t, "cluster networks", mustEdge(t, s, shoot, "Networks"), fc.NetShoot)
	expectIDs(t, "cluster routers", mustEdge(t, s, shoot, "Routers"), fc.RouterShoot)
}

func TestLoadBalancerStatusTree(t *testing.T) {
	_, s := setup(t, true)
	st, err := resource.LoadBalancerStatus(context.Background(), s, fc.LBWeb)
	if err != nil {
		t.Fatal(err)
	}
	if st.Name != "web-lb" || len(st.Children) != 1 || len(st.Children[0].Children) != 1 {
		t.Fatalf("status tree shape: %+v", st)
	}
	pool := st.Children[0].Children[0]
	if pool.Kind != resource.KindPool || len(pool.Children) != 3 {
		t.Fatalf("pool node: %+v", pool)
	}
	var member resource.StatusNode
	for _, c := range pool.Children {
		if c.ID == fc.MemberWeb2 {
			member = c
		}
	}
	if member.Oper != "ERROR" || member.Detail != "10.0.0.12:80" || member.ParentID != fc.PoolWeb {
		t.Errorf("member web-2: %+v", member)
	}
	if st.Problems() != 1 {
		t.Errorf("problems = %d, want 1 (member web-2)", st.Problems())
	}
}

func steps(p resource.DeletePlan) []string {
	var out []string
	for _, st := range p.Steps {
		out = append(out, st.Desc)
	}
	return out
}

func TestDeletePlans(t *testing.T) {
	f, s := setup(t, true)
	ctx := context.Background()
	mk := func(kind resource.Kind, id string) resource.DeletePlan {
		t.Helper()
		p, err := resource.PlanDelete(ctx, s, get(t, s, kind, id))
		if err != nil {
			t.Fatalf("plan %s: %v", id, err)
		}
		return p
	}
	exec := func(p resource.DeletePlan) {
		t.Helper()
		if err := p.Execute(ctx, s, func(string) {}); err != nil {
			t.Fatalf("execute %s: %v", p.Target.Display(), err)
		}
	}

	// Server: impacts only.
	p := mk(resource.KindServer, fc.ServerWeb1)
	impacts := map[string]int{}
	for _, im := range p.Impacts {
		impacts[im.Edge] = len(im.Items)
	}
	if impacts["Floating IPs"] != 1 || impacts["Volumes"] != 1 || impacts["LB pool members"] != 1 || len(p.Steps) != 0 || p.Blocked() {
		t.Errorf("server plan: impacts %v steps %v blockers %v", impacts, steps(p), p.Blockers)
	}
	// Boot-from-volume: the root disk is deleted with the server, and the plan says so.
	p = mk(resource.KindServer, fc.ServerDB1)
	if len(p.Impacts) == 0 || !strings.Contains(p.Impacts[0].What, "DELETED with the server") || p.Impacts[0].Items[0].ID != fc.VolDBRoot {
		t.Errorf("db-1 plan impacts: %+v", p.Impacts)
	}

	// Plain network delete is refused by Neutron; the plan explains why.
	priv := get(t, s, resource.KindNetwork, fc.NetPrivate)
	if act, _ := resource.SpecFor(resource.KindNetwork).Action("delete", priv); act.Run(ctx, s, priv) == nil {
		t.Fatal("deleting a network in use should fail")
	}
	p = mk(resource.KindNetwork, fc.NetPrivate)
	var blockers []string
	for _, b := range p.Blockers {
		blockers = append(blockers, b.Res.ID)
	}
	for _, id := range []string{fc.ServerWeb1, fc.ServerWeb2, fc.ServerDB1, fc.LBWeb} {
		if !slices.Contains(blockers, id) {
			t.Errorf("network blockers %v miss %s", blockers, id)
		}
	}
	joined := strings.Join(steps(p), "\n")
	for _, want := range []string{"remove interface 10.0.0.1 from router router1", "delete unused port reserved-vip", "delete orphaned (its server is gone) port 10.0.0.98"} {
		if !strings.Contains(joined, want) {
			t.Errorf("network steps miss %q:\n%s", want, joined)
		}
	}
	if err := p.Execute(ctx, s, func(string) {}); err == nil {
		t.Error("a blocked plan must not execute")
	}

	// Router: disassociate FIPs, remove interfaces, then delete.
	p = mk(resource.KindRouter, fc.Router1)
	if got := steps(p); len(got) != 3 || !strings.HasPrefix(got[0], "disassociate floating IP") || !strings.HasPrefix(got[2], "remove interface") {
		t.Fatalf("router steps: %v", got)
	}
	exec(p)
	if _, ok := f.Get("routers", fc.Router1); ok {
		t.Error("router still exists")
	}

	// Security group: remove from ports first.
	p = mk(resource.KindSecGroup, fc.SGWeb)
	if len(p.Steps) != 2 || !strings.Contains(p.Steps[0].Desc, "of server web-") {
		t.Fatalf("sg steps: %v", steps(p))
	}
	exec(p)
	if _, ok := f.Get("security_groups", fc.SGWeb); ok {
		t.Error("security group still exists")
	}
	if p := mk(resource.KindSecGroup, fc.SGDefault); !p.Blocked() {
		t.Error("default security group must be blocked")
	}

	// Volume: snapshots hold data and are never deleted implicitly – they block.
	p = mk(resource.KindVolume, fc.VolData)
	if got := steps(p); len(got) != 1 || !strings.HasPrefix(got[0], "detach from server web-1") || !p.Blocked() || p.Blockers[0].Res.ID != fc.SnapData {
		t.Fatalf("volume plan: steps %v blockers %+v", got, p.Blockers)
	}
	exec(mk(resource.KindSnapshot, fc.SnapData)) // the user deletes the snapshot explicitly …
	exec(mk(resource.KindVolume, fc.VolData))    // … then the volume goes
	if _, ok := f.Get("volumes", fc.VolData); ok {
		t.Error("volume still exists")
	}
	// A root disk cannot be detached: blocked by its server.
	if p := mk(resource.KindVolume, fc.VolDBRoot); !p.Blocked() || p.Blockers[0].Res.ID != fc.ServerDB1 {
		t.Errorf("root volume plan: %+v", p.Blockers)
	}

	// Port owned by a router interface: remove the interface instead, after
	// disassociating the floating IP that is routed through it.
	p = mk(resource.KindPort, fc.PortShootIF)
	if got := steps(p); len(got) != 2 || !strings.HasPrefix(got[0], "disassociate floating IP 203.0.113.60") || !strings.HasPrefix(got[1], "remove interface 10.250.0.1") {
		t.Fatalf("router port steps: %v", got)
	}
	exec(p)
	if _, ok := f.Get("ports", fc.PortShootIF); ok {
		t.Error("router interface port still exists")
	}
	// LB VIP port: blocked by the load balancer.
	if p := mk(resource.KindPort, fc.PortShootVIP); !p.Blocked() || p.Blockers[0].Res.ID != fc.LBShoot {
		t.Errorf("vip port plan: %+v", p.Blockers)
	}
}

func runForm(t *testing.T, s *cloud.Session, r resource.Resource, id string, change map[string]string) error {
	t.Helper()
	act, ok := resource.SpecFor(r.Kind).Action(id, r)
	if !ok || act.Form == nil {
		t.Fatalf("%s has no form action %q", r.Kind, id)
	}
	form, err := act.Form(context.Background(), s, r)
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{}
	for _, f := range form.Fields {
		values[f.Key] = f.Value
	}
	for k, v := range change {
		values[k] = v
	}
	return act.RunWith(context.Background(), s, r, values)
}

func TestStuckVolumes(t *testing.T) {
	f, s := setup(t, true)
	ctx := context.Background()

	stuck := get(t, s, resource.KindVolume, fc.VolStuck)
	if why, ok := resource.VolumeStuck(stuck); !ok || !strings.HasPrefix(why, "stuck in detaching") {
		t.Errorf("VolumeStuck = %q %v", why, ok)
	}
	if !strings.HasPrefix(stuck.Cells[2], "detaching (") {
		t.Errorf("status cell should show how long: %q", stuck.Cells[2])
	}

	// Reset state suggests available/detached for a stuck detach without live server.
	act, _ := resource.SpecFor(resource.KindVolume).Action("reset-state", stuck)
	form, _ := act.Form(ctx, s, stuck)
	if form.Fields[0].Value != "in-use" && form.Fields[0].Value != "available" {
		t.Errorf("suggested state %q", form.Fields[0].Value)
	}
	if err := runForm(t, s, stuck, "reset-state", map[string]string{"status": "available", "attach": "detached"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.Get("volumes", fc.VolStuck); got["status"] != "available" || len(got["attachments"].([]any)) != 0 {
		t.Errorf("after reset: %v %v", got["status"], got["attachments"])
	}

	// Non-admins get a clean "forbidden".
	_, user := setup(t, false)
	err := runForm(t, user, get(t, user, resource.KindVolume, fc.VolData), "reset-state", nil)
	if !resource.IsForbidden(err) {
		t.Errorf("non-admin reset-state: %v", err)
	}
}

func TestStuckVolumeDeletePlan(t *testing.T) {
	f, s := setup(t, true)
	ctx := context.Background()
	p, err := resource.PlanDelete(ctx, s, get(t, s, resource.KindVolume, fc.VolStuck))
	if err != nil {
		t.Fatal(err)
	}
	if got := steps(p); len(got) != 1 || !strings.Contains(got[0], "clear the stale attachment to deleted server") || p.Blocked() {
		t.Fatalf("stuck volume plan: %v blockers=%v", got, p.Blockers)
	}
	if err := p.Execute(ctx, s, func(string) {}); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.Get("volumes", fc.VolStuck); ok {
		t.Error("stuck volume still exists")
	}

	// A snapshot stuck in "deleting" is reset to error first.
	p, _ = resource.PlanDelete(ctx, s, get(t, s, resource.KindSnapshot, fc.SnapStuck))
	if got := steps(p); len(got) != 1 || !strings.Contains(got[0], "reset snapshot db-root-before-upgrade from deleting to error") {
		t.Fatalf("stuck snapshot plan: %v", got)
	}
	if err := p.Execute(ctx, s, func(string) {}); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.Get("snapshots", fc.SnapStuck); ok {
		t.Error("stuck snapshot still exists")
	}
}

func TestVolumeSetAndForceActions(t *testing.T) {
	f, s := setup(t, true)
	scratch := get(t, s, resource.KindVolume, fc.VolScratch)
	err := runForm(t, s, scratch, "set", map[string]string{
		"name": "scratch-2", "description": "renamed", "size": "150", "type": "hdd", "bootable": "true", "readonly": "true",
	})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := f.Get("volumes", fc.VolScratch)
	meta, _ := got["metadata"].(map[string]any)
	if got["name"] != "scratch-2" || got["description"] != "renamed" || got["size"] != float64(150) ||
		got["volume_type"] != "hdd" || got["bootable"] != "true" || meta["readonly"] != "True" {
		t.Errorf("after set: %v", got)
	}
	if err := runForm(t, s, get(t, s, resource.KindVolume, fc.VolScratch), "set", map[string]string{"size": "10"}); err == nil {
		t.Error("shrinking must be refused")
	}

	data := get(t, s, resource.KindVolume, fc.VolData)
	if err := run(t, s, data, "force-detach"); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.Get("volumes", fc.VolData); len(got["attachments"].([]any)) != 0 {
		t.Error("force detach left attachments")
	}
	if err := run(t, s, get(t, s, resource.KindVolume, fc.VolData), "force-delete"); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.Get("volumes", fc.VolData); ok {
		t.Error("force delete left the volume")
	}
}

func TestResetStateChoices(t *testing.T) {
	f, s := setup(t, true)
	ctx := context.Background()
	choices := func(id string) resource.Choices {
		t.Helper()
		act, ok := resource.SpecFor(resource.KindVolume).Action("reset-state", get(t, s, resource.KindVolume, id))
		if !ok || act.Choices == nil {
			t.Fatal("no quick pick for reset state")
		}
		ch, err := act.Choices(ctx, s, get(t, s, resource.KindVolume, id))
		if err != nil {
			t.Fatal(err)
		}
		return ch
	}
	first := func(ch resource.Choices) string {
		c := ch.Options[0]
		return fmt.Sprintf("%c %s %v %s", c.Key, c.Label, c.Suggested, c.Note)
	}
	// Stuck detaching from a deleted server: available/detached.
	if got := first(choices(fc.VolStuck)); got != "a available / detached true the server is gone" {
		t.Errorf("stuck-detaching: %q", got)
	}
	// Stuck reserved while the server still has it: in-use/attached, moved up.
	f.Set("volumes", fc.VolData, map[string]any{"status": "reserved"})
	ch := choices(fc.VolData)
	if got := first(ch); got != "i in-use / attached true still attached to a server" {
		t.Errorf("reserved: %q", got)
	}
	if len(ch.Options) != 3 {
		t.Errorf("the suggestion should replace its twin, got %d options", len(ch.Options))
	}
	// Nothing wrong: no suggestion.
	f.Set("volumes", fc.VolData, map[string]any{"status": "in-use"})
	for _, c := range choices(fc.VolData).Options {
		if c.Suggested {
			t.Errorf("suggestion for a healthy volume: %+v", c)
		}
	}
}

func TestVolumeSetChangesOnlyWhatIsGiven(t *testing.T) {
	f, s := setup(t, true)
	ctx := context.Background()
	r := get(t, s, resource.KindVolume, fc.VolData)
	act, _ := resource.SpecFor(resource.KindVolume).Action("set", r)
	// Only the size: no rename, no retype, nothing else.
	if err := act.RunWith(ctx, s, r, map[string]string{"size": "30"}); err != nil {
		t.Fatal(err)
	}
	got, _ := f.Get("volumes", fc.VolData)
	if got["size"] != float64(30) && got["size"] != 30 {
		t.Errorf("size %v", got["size"])
	}
	if got["name"] != "data-1" {
		t.Errorf("renamed to %q", got["name"])
	}
	for _, c := range f.Calls() {
		if c.Method == "PUT" || strings.Contains(c.Body, "retype") || strings.Contains(c.Body, "bootable") || strings.Contains(c.Body, "readonly") {
			t.Errorf("changed more than the size: %v", c)
		}
	}
	// The quick pick offers one thing at a time.
	ch, err := act.Choices(ctx, s, r)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, c := range ch.Options {
		keys = append(keys, string(c.Key)+" "+c.Label)
	}
	if got := strings.Join(keys, ", "); got != "n name…, d description…, s size…, t type…, b make bootable, r make read-only" {
		t.Errorf("options: %s", got)
	}
}
