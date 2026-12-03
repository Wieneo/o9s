package resource_test

// These tests pin down that delete plans never reach beyond what the user
// selected: other projects' resources and independent data (snapshots,
// protected images) block instead of being changed automatically.

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Wieneo/o9s/internal/cloud"
	fc "github.com/Wieneo/o9s/internal/fakecloud"
	"github.com/Wieneo/o9s/internal/resource"
)

func blockerIDs(p resource.DeletePlan) []string {
	var ids []string
	for _, b := range p.Blockers {
		ids = append(ids, b.Res.ID)
	}
	return ids
}

func mkPlan(t *testing.T, s *cloud.Session, kind resource.Kind, id string) resource.DeletePlan {
	t.Helper()
	p, err := resource.PlanDelete(context.Background(), s, get(t, s, kind, id))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// The private network carries amphora VRRP ports of the Octavia service
// project. A non-admin network owner can see them, but cannot see the
// amphora VMs (404) – they must not be mistaken for orphans and deleted.
func TestNeverTouchesOtherProjectsPorts(t *testing.T) {
	for _, admin := range []bool{false, true} {
		_, s := setup(t, admin)
		p := mkPlan(t, s, resource.KindNetwork, fc.NetPrivate)
		for _, st := range steps(p) {
			if strings.Contains(st, "10.0.0.31") || strings.Contains(st, "10.0.0.32") {
				t.Errorf("admin=%v: plan changes another project's port: %q", admin, st)
			}
		}
		if !slices.Contains(blockerIDs(p), fc.PortAmp1VRRP) && !slices.Contains(blockerIDs(p), fc.ServerAmp1) {
			t.Errorf("admin=%v: amphora port should block, blockers: %v", admin, blockerIDs(p))
		}
		if err := p.Execute(context.Background(), s, func(string) {}); err == nil {
			t.Errorf("admin=%v: blocked plan executed", admin)
		}
	}
	// Orphan detection must not flag them for non-admins either.
	_, user := setup(t, false)
	res, _ := resource.Orphans(context.Background(), user)
	for _, r := range res {
		if r.ID == fc.PortAmp1VRRP || r.ID == fc.PortAmp2VRRP {
			t.Errorf("non-admin orphans flag another project's port %s: %s", r.ID, r.Note)
		}
	}
}

// As admin, deleting the external network must not clear other projects'
// router gateways (here: demo's routers, seen from the service project).
func TestExternalNetworkDoesNotClearForeignGateways(t *testing.T) {
	_, s := setup(t, true)
	p := mkPlan(t, s, resource.KindNetwork, fc.NetPublic) // owned by the service project
	for _, st := range steps(p) {
		if strings.Contains(st, "clear the external gateway") {
			t.Errorf("plan clears a foreign gateway: %q", st)
		}
	}
	if !slices.Contains(blockerIDs(p), fc.Router1) || !slices.Contains(blockerIDs(p), fc.RouterShoot) {
		t.Errorf("foreign routers should block: %v", blockerIDs(p))
	}
}

// Deleting one subnet of a dual-stack network removes only that subnet's IP
// and router interface – not whole ports.
func TestSubnetDeleteOnlyRemovesItsOwnIPs(t *testing.T) {
	f, s := setup(t, true)
	p := mkPlan(t, s, resource.KindSubnet, fc.SubPrivV6)
	got := steps(p)
	if len(got) != 1 || !strings.Contains(got[0], "remove this subnet's IP from port reserved-vip") {
		t.Fatalf("v6 subnet steps: %v (blockers %v)", got, blockerIDs(p))
	}
	if err := p.Execute(context.Background(), s, func(string) {}); err != nil {
		t.Fatal(err)
	}
	port, ok := f.Get("ports", fc.PortOrphan)
	if !ok || len(port["fixed_ips"].([]any)) != 1 {
		t.Errorf("port should survive with its v4 IP: %v", port)
	}
}

// Snapshots and protected images are independent of what was selected.
func TestNeverDeletesIndependentData(t *testing.T) {
	_, s := setup(t, true)
	if p := mkPlan(t, s, resource.KindVolume, fc.VolData); !slices.Contains(blockerIDs(p), fc.SnapData) {
		t.Errorf("snapshot should block the volume delete: %v", steps(p))
	}
	amp := get(t, s, resource.KindImage, fc.ImageAmphora)
	if p := mkPlan(t, s, resource.KindImage, fc.ImageAmphora); !p.Blocked() || len(p.Steps) != 0 {
		t.Errorf("protected image must block, not be unprotected: steps %v", steps(p))
	}
	if err := run(t, s, amp, "unprotect"); err != nil {
		t.Fatal(err)
	}
	if p := mkPlan(t, s, resource.KindImage, fc.ImageAmphora); p.Blocked() {
		t.Errorf("after explicit unprotect the image is deletable: %v", p.Blockers)
	}
}

// Ports reserved as virtual IPs via allowed-address-pairs are not orphans.
func TestKeepalivedVIPIsNotAnOrphan(t *testing.T) {
	_, s := setup(t, true)
	res, _ := resource.Orphans(context.Background(), s)
	for _, r := range res {
		if r.ID == fc.PortKeepalived {
			t.Errorf("keepalived VIP port reported as orphan: %s", r.Note)
		}
	}
}
