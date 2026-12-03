package resource_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Wieneo/o9s/internal/cloud"
	fc "github.com/Wieneo/o9s/internal/fakecloud"
	"github.com/Wieneo/o9s/internal/resource"
)

func setup(t *testing.T, admin bool) (*fc.Cloud, *cloud.Session) {
	t.Helper()
	f := fc.New(fc.Options{Admin: admin})
	t.Cleanup(f.Close)
	s, err := f.Session(context.Background())
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	return f, s
}

func get(t *testing.T, s *cloud.Session, kind resource.Kind, id string) resource.Resource {
	t.Helper()
	r, err := resource.SpecFor(kind).Get(context.Background(), s, resource.Ref{Kind: kind, ID: id})
	if err != nil {
		t.Fatalf("get %s %s: %v", kind, id, err)
	}
	return r
}

func edge(t *testing.T, s *cloud.Session, r resource.Resource, name string) ([]resource.Resource, error) {
	t.Helper()
	sp := resource.SpecFor(r.Kind)
	for _, e := range sp.Edges {
		if e.Name == name {
			return e.Resolve(context.Background(), s, r)
		}
	}
	t.Fatalf("%s has no edge %q", r.Kind, name)
	return nil, nil
}

func mustEdge(t *testing.T, s *cloud.Session, r resource.Resource, name string) []resource.Resource {
	t.Helper()
	res, err := edge(t, s, r, name)
	if err != nil {
		t.Fatalf("%s %s → %s: %v", r.Kind, r.Display(), name, err)
	}
	return res
}

func ids(rs []resource.Resource) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.ID)
	}
	slices.Sort(out)
	return out
}

func sorted(ss ...string) []string {
	slices.Sort(ss)
	return ss
}

func expectIDs(t *testing.T, what string, got []resource.Resource, want ...string) {
	t.Helper()
	if g, w := ids(got), sorted(want...); !slices.Equal(g, w) {
		t.Errorf("%s: got %v, want %v", what, g, w)
	}
}

func TestListEveryKind(t *testing.T) {
	_, s := setup(t, true)
	for _, sp := range resource.All() {
		if sp.List == nil {
			continue
		}
		res, err := sp.List(context.Background(), s)
		if err != nil {
			t.Errorf("list %s: %v", sp.Plural, err)
			continue
		}
		for _, r := range res {
			if len(r.Cells) != len(sp.Columns) {
				t.Errorf("%s %s: %d cells for %d columns", sp.Kind, r.ID, len(r.Cells), len(sp.Columns))
			}
		}
	}
}

func TestProjectScoping(t *testing.T) {
	_, s := setup(t, true)
	ctx := context.Background()
	srv, _ := resource.SpecFor(resource.KindServer).List(ctx, s)
	expectIDs(t, "servers in demo project", srv, fc.ServerWeb1, fc.ServerWeb2, fc.ServerDB1, fc.ServerNode)

	s.SetAllProjects(true)
	srv, _ = resource.SpecFor(resource.KindServer).List(ctx, s)
	expectIDs(t, "servers in all projects", srv, fc.ServerWeb1, fc.ServerWeb2, fc.ServerDB1, fc.ServerNode, fc.ServerAmp1, fc.ServerAmp2)

	// Networks in project mode include external/shared ones, like the CLI.
	s.SetAllProjects(false)
	nets, _ := resource.SpecFor(resource.KindNetwork).List(ctx, s)
	expectIDs(t, "networks", nets, fc.NetPrivate, fc.NetPublic, fc.NetShoot)
}

func TestServerTableShowsNames(t *testing.T) {
	_, s := setup(t, true)
	srv, err := resource.SpecFor(resource.KindServer).List(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	cols := resource.SpecFor(resource.KindServer).Columns
	for _, r := range srv {
		if r.ID != fc.ServerWeb1 {
			continue
		}
		cell := func(c string) string { return r.Cells[slices.Index(cols, c)] }
		if cell("IMAGE") != "ubuntu-24.04" || cell("FLAVOR") != "m1.small" || cell("NETWORKS") != "10.0.0.11, 203.0.113.11*" {
			t.Errorf("web-1 cells: %v", r.Cells)
		}
	}
}

// The headline use case: LB → amphorae → compute instances → their ports.
func TestLoadBalancerToAmphoraeToInstances(t *testing.T) {
	_, s := setup(t, true)
	lb := get(t, s, resource.KindLoadBalancer, fc.LBWeb)

	amps := mustEdge(t, s, lb, "Amphorae")
	expectIDs(t, "lb amphorae", amps, fc.Amphora1, fc.Amphora2)

	for _, a := range amps {
		inst := mustEdge(t, s, a, "Instance")
		if len(inst) != 1 || inst[0].Kind != resource.KindServer || !strings.HasPrefix(inst[0].Name, "amphora-") {
			t.Fatalf("amphora %s instance: %+v", a.ID, inst)
		}
		if got := mustEdge(t, s, inst[0], "Ports"); len(got) != 2 {
			t.Errorf("amphora instance ports: got %d, want 2 (mgmt + vrrp)", len(got))
		}
		// And back: instance → amphora.
		back := mustEdge(t, s, inst[0], "Amphora")
		expectIDs(t, "instance → amphora", back, a.ID)
	}

	expectIDs(t, "lb listeners", mustEdge(t, s, lb, "Listeners"), fc.Listener80)
	expectIDs(t, "lb pools", mustEdge(t, s, lb, "Pools"), fc.PoolWeb)
	expectIDs(t, "lb vip port", mustEdge(t, s, lb, "VIP port"), fc.PortVIP)
	expectIDs(t, "lb floating ip", mustEdge(t, s, lb, "Floating IPs"), fc.FIPVIP)
	expectIDs(t, "lb vip network", mustEdge(t, s, lb, "VIP network"), fc.NetPrivate)
}

func TestDanglingReferenceIsVisible(t *testing.T) {
	_, s := setup(t, true)
	amp := get(t, s, resource.KindAmphora, fc.Amphora3)
	inst := mustEdge(t, s, amp, "Instance")
	if len(inst) != 1 || !inst[0].Missing || inst[0].ID != fc.ServerGone {
		t.Fatalf("expected a missing server placeholder, got %+v", inst)
	}
}

func TestServerRelations(t *testing.T) {
	_, s := setup(t, true)
	web1 := get(t, s, resource.KindServer, fc.ServerWeb1)

	expectIDs(t, "ports", mustEdge(t, s, web1, "Ports"), fc.PortWeb1)
	expectIDs(t, "networks", mustEdge(t, s, web1, "Networks"), fc.NetPrivate)
	expectIDs(t, "floating ips", mustEdge(t, s, web1, "Floating IPs"), fc.FIPWeb1)
	expectIDs(t, "volumes", mustEdge(t, s, web1, "Volumes"), fc.VolData)
	expectIDs(t, "security groups", mustEdge(t, s, web1, "Security groups"), fc.SGDefault, fc.SGWeb)
	expectIDs(t, "image", mustEdge(t, s, web1, "Image"), fc.ImageUbuntu)
	expectIDs(t, "flavor (by embedded name)", mustEdge(t, s, web1, "Flavor"), fc.FlavorSmall)
	expectIDs(t, "pool members", mustEdge(t, s, web1, "LB pool members"), fc.MemberWeb1)
	if got := mustEdge(t, s, web1, "Amphora"); len(got) != 0 {
		t.Errorf("regular server should have no amphora, got %v", ids(got))
	}

	// Boot-from-volume server: no image, but the root volume points to it.
	db1 := get(t, s, resource.KindServer, fc.ServerDB1)
	if got := mustEdge(t, s, db1, "Image"); len(got) != 0 {
		t.Errorf("db-1 image: %v", ids(got))
	}
	root := get(t, s, resource.KindVolume, fc.VolDBRoot)
	expectIDs(t, "root volume source image", mustEdge(t, s, root, "Source image"), fc.ImageUbuntu)
	expectIDs(t, "root volume attached to", mustEdge(t, s, root, "Attached to"), fc.ServerDB1)
}

func TestNetworkSideRelations(t *testing.T) {
	_, s := setup(t, true)

	vip := get(t, s, resource.KindPort, fc.PortVIP)
	expectIDs(t, "vip port device", mustEdge(t, s, vip, "Device"), fc.LBWeb)

	fip := get(t, s, resource.KindFloatingIP, fc.FIPVIP)
	expectIDs(t, "fip attached to", mustEdge(t, s, fip, "Attached to"), fc.LBWeb)
	fip1 := get(t, s, resource.KindFloatingIP, fc.FIPWeb1)
	expectIDs(t, "fip attached to server", mustEdge(t, s, fip1, "Attached to"), fc.ServerWeb1)

	// Members only exist below a pool and remember it as their parent.
	pool := get(t, s, resource.KindPool, fc.PoolWeb)
	members := mustEdge(t, s, pool, "Members")
	expectIDs(t, "pool members", members, fc.MemberWeb1, fc.MemberWeb2)
	for _, m := range members {
		if m.ParentID != fc.PoolWeb {
			t.Errorf("member %s parent = %q", m.ID, m.ParentID)
		}
		if m.ID == fc.MemberWeb1 {
			// Reloading a member (tree ctrl-r) goes through Ref(), which carries the pool.
			again, err := resource.SpecFor(resource.KindMember).Get(context.Background(), s, m.Ref())
			if err != nil || again.ID != m.ID || again.ParentID != fc.PoolWeb {
				t.Errorf("member reload: %+v, %v", again, err)
			}
			expectIDs(t, "member → server", mustEdge(t, s, m, "Server"), fc.ServerWeb1)
		}
	}

	priv := get(t, s, resource.KindNetwork, fc.NetPrivate)
	expectIDs(t, "network routers", mustEdge(t, s, priv, "Routers"), fc.Router1)
	expectIDs(t, "network subnets", mustEdge(t, s, priv, "Subnets"), fc.SubPrivate, fc.SubPrivV6)
	expectIDs(t, "network lbs", mustEdge(t, s, priv, "Load balancers"), fc.LBWeb, fc.LBBroken)
	// The port of a deleted server shows up as a dangling reference.
	expectIDs(t, "network servers", mustEdge(t, s, priv, "Servers"), fc.ServerWeb1, fc.ServerWeb2, fc.ServerDB1, fc.ServerAmp1, fc.ServerAmp2, fc.ServerGone)

	pub := get(t, s, resource.KindNetwork, fc.NetPublic)
	expectIDs(t, "gateway routers", mustEdge(t, s, pub, "Routers (gateway)"), fc.Router1, fc.RouterShoot)

	rt := get(t, s, resource.KindRouter, fc.Router1)
	expectIDs(t, "router subnets", mustEdge(t, s, rt, "Subnets"), fc.SubPrivate)
	expectIDs(t, "router fips", mustEdge(t, s, rt, "Floating IPs"), fc.FIPWeb1, fc.FIPVIP)

	sg := get(t, s, resource.KindSecGroup, fc.SGWeb)
	expectIDs(t, "sg servers", mustEdge(t, s, sg, "Servers"), fc.ServerWeb1, fc.ServerWeb2)
	expectIDs(t, "sg remote groups", mustEdge(t, s, sg, "Remote groups"), fc.SGDefault)
}

func TestNonAdminDegradesGracefully(t *testing.T) {
	_, s := setup(t, false)
	lb := get(t, s, resource.KindLoadBalancer, fc.LBWeb)
	_, err := edge(t, s, lb, "Amphorae")
	if !resource.IsForbidden(err) {
		t.Fatalf("amphorae as non-admin: want forbidden, got %v", err)
	}
	if _, err := resource.SpecFor(resource.KindAmphora).List(context.Background(), s); !resource.IsForbidden(err) {
		t.Fatalf("amphora list as non-admin: want forbidden, got %v", err)
	}
	// Non-admins only see their own servers; the VIP port's LB still resolves.
	vip := get(t, s, resource.KindPort, fc.PortVIP)
	expectIDs(t, "vip device", mustEdge(t, s, vip, "Device"), fc.LBWeb)
	if !strings.Contains(resource.ShortError(err), "forbidden") {
		t.Errorf("short error: %q", resource.ShortError(err))
	}
}

func run(t *testing.T, s *cloud.Session, r resource.Resource, action string) error {
	t.Helper()
	act, ok := resource.SpecFor(r.Kind).Action(action, r)
	if !ok {
		t.Fatalf("%s %s has no applicable action %q", r.Kind, r.Display(), action)
	}
	return act.Run(context.Background(), s, r)
}

func TestActions(t *testing.T) {
	f, s := setup(t, true)

	web1 := get(t, s, resource.KindServer, fc.ServerWeb1)
	if _, ok := resource.SpecFor(resource.KindServer).Action("start", web1); ok {
		t.Error("start must not be offered for an ACTIVE server")
	}
	if err := run(t, s, web1, "stop"); err != nil {
		t.Fatal(err)
	}
	if got := get(t, s, resource.KindServer, fc.ServerWeb1).Status; got != "SHUTOFF" {
		t.Errorf("after stop: %s", got)
	}

	amp := get(t, s, resource.KindAmphora, fc.Amphora2)
	if err := run(t, s, amp, "failover"); err != nil {
		t.Fatal(err)
	}
	calls := f.Calls()
	if !slices.ContainsFunc(calls, func(c fc.Call) bool {
		return c.Method == "PUT" && strings.HasSuffix(c.Path, "/octavia/amphorae/"+fc.Amphora2+"/failover")
	}) {
		t.Errorf("no amphora failover call recorded: %v", calls)
	}

	// Deleting an LB with children fails with Octavia's message; cascade works.
	lb := get(t, s, resource.KindLoadBalancer, fc.LBWeb)
	err := run(t, s, lb, "delete")
	if err == nil || !strings.Contains(resource.ShortError(err), "it has children") {
		t.Fatalf("delete lb without cascade: %v (%s)", err, resource.ShortError(err))
	}
	plan, err := resource.PlanDelete(context.Background(), s, lb)
	if err != nil || plan.Final == nil || !strings.Contains(plan.FinalDesc, "cascade") {
		t.Fatalf("lb plan should cascade: %+v %v", plan, err)
	}
	if err := plan.Execute(context.Background(), s, func(string) {}); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.Get("loadbalancers", fc.LBWeb); ok {
		t.Error("lb still exists after cascade delete")
	}
	if _, ok := f.Get("amphorae", fc.Amphora1); ok {
		t.Error("amphorae should go with their load balancer")
	}

	fip := get(t, s, resource.KindFloatingIP, fc.FIPWeb1)
	if err := run(t, s, fip, "disassociate"); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.Get("floatingips", fc.FIPWeb1); got["port_id"] != "" {
		t.Errorf("fip still associated: %v", got["port_id"])
	}

	vol := get(t, s, resource.KindVolume, fc.VolData)
	if err := run(t, s, vol, "detach"); err != nil {
		t.Fatal(err)
	}
	if got := get(t, s, resource.KindVolume, fc.VolData).Status; got != "available" {
		t.Errorf("volume after detach: %s", got)
	}

}
