package resource_test

import (
	"context"
	"strings"
	"testing"

	fc "github.com/Wieneo/o9s/internal/fakecloud"
	"github.com/Wieneo/o9s/internal/resource"
)

type finding struct{ note, fix string }

func inconsistencies(t *testing.T, f *fc.Cloud) map[string]finding {
	t.Helper()
	s, err := f.Session(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	rs, err := resource.Inconsistencies(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]finding{}
	for _, r := range rs {
		out[r.ID] = finding{r.Note, r.Fix}
	}
	return out
}

func expectFinding(t *testing.T, got map[string]finding, id, note, fix string) {
	t.Helper()
	f, ok := got[id]
	if !ok {
		t.Errorf("%s not reported", id)
		return
	}
	if !strings.Contains(f.note, note) || !strings.Contains(f.fix, fix) {
		t.Errorf("%s: got %q → %q, want %q → %q", id, f.note, f.fix, note, fix)
	}
}

func TestInconsistencies(t *testing.T) {
	f, _ := setup(t, true)
	got := inconsistencies(t, f)

	// The three volume cases from the demo fixtures.
	expectFinding(t, got, fc.VolStale, "Cinder: attached to web-1 · Nova: web-1 does not have it", "force detach")
	expectFinding(t, got, fc.VolScratch, "Nova: attached to web-2 · Cinder: available", "openstack server remove volume web-2 scratch")
	expectFinding(t, got, fc.VolStuck, "Nova: server no longer exists", "reset state → available / detached")
	if !strings.Contains(got[fc.VolStuck].note, "stuck in detaching") {
		t.Errorf("stuck state not reported: %q", got[fc.VolStuck].note)
	}
	// Consistent things stay out: attached volumes Nova agrees on, the OVN
	// LB without amphorae, the active/standby LB with both amphorae.
	for _, id := range []string{fc.VolData, fc.VolDBRoot, fc.VolPVC, fc.VolNodeRoot, fc.LBShoot, fc.LBWeb, fc.ServerWeb1, fc.ServerDB1} {
		if fnd, ok := got[id]; ok {
			t.Errorf("%s reported although consistent: %q", id, fnd.note)
		}
	}
	if len(got) != 3 {
		t.Errorf("want 3 findings, got %d: %v", len(got), got)
	}
}

func TestInconsistenciesMore(t *testing.T) {
	f, _ := setup(t, true)
	old := "2026-10-01T09:30:00.000000"
	f.Set("volumes", fc.VolData, map[string]any{"status": "reserved", "updated_at": old}) // stuck reservation, Nova has it
	f.Set("volumes", fc.VolDBRoot, map[string]any{"attachments": []any{}})                // in-use, Cinder lost the attachment
	f.Set("servers", fc.ServerWeb2, map[string]any{"OS-EXT-STS:task_state": "rebooting"}) // for a month
	f.Set("servers", fc.ServerNode, map[string]any{"OS-EXT-STS:power_state": 4})          // ACTIVE, but shut down
	f.Drop("amphorae", fc.Amphora2)                                                       // web-lb loses its BACKUP
	got := inconsistencies(t, f)

	expectFinding(t, got, fc.VolData, "stuck in reserved", "reset state → in-use / attached")
	expectFinding(t, got, fc.VolDBRoot, "Nova: attached to db-1 · Cinder: no attachment", "server remove volume db-1 db-root")
	expectFinding(t, got, fc.ServerWeb2, "Nova: task rebooting running for", "openstack server set --state active web-2")
	expectFinding(t, got, fc.ServerNode, "Nova: ACTIVE · hypervisor: SHUTDOWN", "start it")
	expectFinding(t, got, fc.LBWeb, "the BACKUP amphora is missing", "failover the load balancer")
	// web-2 is busy (rebooting): its volume disagreement waits until the task ends.
	if fnd, ok := got[fc.VolScratch]; ok {
		t.Errorf("scratch reported while web-2 is busy: %q", fnd.note)
	}
}

func TestInconsistenciesNonAdmin(t *testing.T) {
	f, _ := setup(t, false)
	f.Drop("amphorae", fc.Amphora2)
	got := inconsistencies(t, f)
	// Amphorae are admin-only: no claims about load balancers.
	if fnd, ok := got[fc.LBWeb]; ok {
		t.Errorf("LB reported without amphora access: %q", fnd.note)
	}
	expectFinding(t, got, fc.VolStale, "Nova: web-1 does not have it", "force detach")
}
