package resource

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/volumes"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	"github.com/gophercloud/gophercloud/v2/openstack/loadbalancer/v2/amphorae"
	"github.com/gophercloud/gophercloud/v2/openstack/loadbalancer/v2/loadbalancers"
	"golang.org/x/sync/errgroup"

	"github.com/Wieneo/o9s/internal/cloud"
)

// settleAfter is how long a resource must have been unchanged before a
// disagreement counts: attaches, detaches and failovers in progress look
// inconsistent for a moment.
const (
	settleAfter    = 5 * time.Minute
	serverTaskSlow = time.Hour // migrations of big disks take a while
)

// Inconsistencies compares what different services record about the same
// thing and lists every disagreement. Each result's Note says what is wrong
// ("Cinder: … · Nova: …") and Fix suggests a remedy.
//
// Volumes (Cinder vs Nova):
//   - Cinder: attached to a server whose Nova record does not have the volume
//   - Cinder: attached to a server that no longer exists
//   - Nova: lists the volume, Cinder has no such attachment
//   - in-use without attachments, available with attachments
//   - stuck in reserved, attaching, detaching, …
//
// Servers (Nova vs the hypervisor): stuck task states, and a status that
// disagrees with the power state.
//
// Load balancers (admin, Octavia vs its amphorae): ACTIVE without amphorae,
// active/standby with only one of the pair.
func Inconsistencies(ctx context.Context, s *cloud.Session) ([]Resource, error) {
	var sn snapshot
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() (err error) { sn.vols, err = SpecFor(KindVolume).List(gctx, s); return err })
	g.Go(func() (err error) { sn.servers, err = SpecFor(KindServer).List(gctx, s); return err })
	g.Go(func() error {
		lbs, err := quiet(SpecFor(KindLoadBalancer).List(gctx, s))
		if err != nil || !s.IsAdmin() {
			return nil
		}
		amps, err := SpecFor(KindAmphora).List(gctx, s)
		if err == nil {
			sn.lbs, sn.amphorae, sn.amphoraeKnown = lbs, amps, true
		}
		return nil
	})
	if err := g.Wait(); err != nil {
		return nil, err
	}
	// Servers Cinder refers to that the list does not have: deleted ones
	// become Missing placeholders; ones we may not see are left out (unknown,
	// so nothing is claimed about them).
	listed := map[string]bool{}
	for _, r := range sn.servers {
		listed[r.ID] = true
	}
	var refs []string
	for _, r := range sn.vols {
		for _, a := range r.Raw.(volumes.Volume).Attachments {
			if !listed[a.ServerID] {
				refs = append(refs, a.ServerID)
			}
		}
	}
	extra, _ := fetch(ctx, s, KindServer, refs...)
	sn.servers = append(sn.servers, extra...)
	return sn.findings(time.Now()), nil
}

// snapshot is what the services said at one point in time; findings
// compares it without further API calls.
type snapshot struct {
	vols, servers, lbs, amphorae []Resource
	amphoraeKnown                bool
}

func (sn snapshot) findings(now time.Time) []Resource {
	var out []Resource
	at := map[Ref]int{}
	report := func(r Resource, problem, fix string) {
		if i, ok := at[r.Ref()]; ok {
			out[i].Note += "; " + problem
			out[i].Fix = cmp.Or(out[i].Fix, fix)
			return
		}
		r.Note, r.Fix = problem, fix
		at[r.Ref()] = len(out)
		out = append(out, r)
	}
	settled := func(t time.Time) bool { return t.IsZero() || now.Sub(t) > settleAfter }

	// What Nova says: which servers list a volume.
	srv := map[string]Resource{}
	novaHas := map[string][]string{}
	for _, r := range sn.servers {
		srv[r.ID] = r
		if r.Missing {
			continue
		}
		for _, av := range r.Raw.(servers.Server).AttachedVolumes {
			novaHas[av.ID] = append(novaHas[av.ID], r.ID)
		}
	}
	name := func(id string) string {
		if r, ok := srv[id]; ok && !r.Missing {
			return r.Display()
		}
		return Short(id) + "…"
	}
	busy := func(id string) bool { // a Nova operation is still running
		r, ok := srv[id]
		return ok && !r.Missing && r.Raw.(servers.Server).TaskState != ""
	}

	for _, r := range sn.vols {
		v := r.Raw.(volumes.Volume)
		stuckWhy, isStuck := stuck(v.Status, v.UpdatedAt)
		// During attaching/detaching the services disagree for a moment;
		// compare only settled volumes (or ones stuck mid-operation).
		compare := settled(v.UpdatedAt) && (!slices.Contains(transitionalStates, v.Status) || isStuck)
		live := 0
		cinderOn := map[string]bool{}
		for _, a := range v.Attachments {
			cinderOn[a.ServerID] = true
			sr, known := srv[a.ServerID]
			switch {
			case !known: // not visible to us: nothing to compare
				live++
			case sr.Missing:
				report(r, fmt.Sprintf("Cinder: attached to server %s… · Nova: server no longer exists", Short(a.ServerID)),
					"reset state → available / detached")
			case !compare || busy(a.ServerID):
				live++
			case !slices.Contains(novaHas[v.ID], a.ServerID):
				report(r, fmt.Sprintf("Cinder: attached to %s · Nova: %s does not have it", name(a.ServerID), name(a.ServerID)),
					"force detach (clears Cinder's attachment)")
			default:
				live++
			}
		}
		for _, sid := range novaHas[v.ID] {
			if cinderOn[sid] || !compare || busy(sid) {
				continue
			}
			cinder := "no attachment"
			if v.Status == "available" {
				cinder = "available"
			}
			report(r, fmt.Sprintf("Nova: attached to %s · Cinder: %s", name(sid), cinder),
				fmt.Sprintf("openstack server remove volume %s %s (if Nova refuses: clean up its block device mapping)", name(sid), r.Display()))
		}
		switch {
		case !compare:
		case v.Status == "in-use" && len(v.Attachments) == 0 && len(novaHas[v.ID]) == 0:
			report(r, "Cinder: in-use without attachments", "reset state → available / detached")
		case v.Status == "available" && live > 0:
			report(r, "Cinder: available, but lists an attachment", "reset state → in-use / attached")
		}
		if isStuck {
			if len(novaHas[v.ID]) > live {
				live = len(novaHas[v.ID])
			}
			status, attach := suggestVolumeState(v, live)
			fix := "reset state → " + status
			if attach != "unchanged" {
				fix += " / " + attach
			}
			if status == "error" {
				fix += ", then delete or retry"
			}
			report(r, "Cinder: "+stuckWhy, fix)
		}
	}

	for _, r := range sn.servers {
		if r.Missing {
			continue
		}
		sv := r.Raw.(servers.Server)
		switch {
		case sv.TaskState != "":
			if !sv.Updated.IsZero() && now.Sub(sv.Updated) > serverTaskSlow {
				report(r, fmt.Sprintf("Nova: task %s running for %s", sv.TaskState, Age(sv.Updated)),
					"openstack server set --state active "+r.Display()+" (admin), then retry")
			}
		case !settled(sv.Updated):
		case sv.Status == "ACTIVE" && (sv.PowerState == servers.SHUTDOWN || sv.PowerState == servers.CRASHED):
			report(r, "Nova: ACTIVE · hypervisor: "+sv.PowerState.String(),
				"start it (Nova's power sync should have caught this; check nova-compute on "+cmp.Or(sv.HypervisorHostname, sv.Host, "its host")+")")
		case sv.Status == "SHUTOFF" && sv.PowerState == servers.RUNNING:
			report(r, "Nova: SHUTOFF · hypervisor: RUNNING",
				"stop it again (check nova-compute on "+cmp.Or(sv.HypervisorHostname, sv.Host, "its host")+")")
		}
	}

	if sn.amphoraeKnown {
		byLB := map[string][]amphorae.Amphora{}
		for _, r := range sn.amphorae {
			a := r.Raw.(amphorae.Amphora)
			if a.Status != "DELETED" {
				byLB[a.LoadbalancerID] = append(byLB[a.LoadbalancerID], a)
			}
		}
		for _, r := range sn.lbs {
			lb := r.Raw.(loadbalancers.LoadBalancer)
			if p := lb.Provider; p != "" && p != "amphora" && p != "octavia" || lb.ProvisioningStatus != "ACTIVE" || !settled(lb.UpdatedAt) {
				continue
			}
			amps := byLB[lb.ID]
			has := func(role string) bool {
				return slices.ContainsFunc(amps, func(a amphorae.Amphora) bool { return a.Role == role })
			}
			switch {
			case len(amps) == 0:
				report(r, "Octavia: ACTIVE · no amphora serves it", "failover the load balancer (rebuilds its amphorae)")
			case has("MASTER") && !has("BACKUP"):
				report(r, "Octavia: active/standby · the BACKUP amphora is missing", "failover the load balancer")
			case has("BACKUP") && !has("MASTER"):
				report(r, "Octavia: active/standby · the MASTER amphora is missing", "failover the load balancer")
			}
		}
	}

	slices.SortStableFunc(out, func(a, b Resource) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Display(), b.Display()))
	})
	return out
}
