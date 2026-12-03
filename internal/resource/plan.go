package resource

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/snapshots"
	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/volumes"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/volumeattach"
	"github.com/gophercloud/gophercloud/v2/openstack/image/v2/images"
	"github.com/gophercloud/gophercloud/v2/openstack/loadbalancer/v2/listeners"
	"github.com/gophercloud/gophercloud/v2/openstack/loadbalancer/v2/loadbalancers"
	"github.com/gophercloud/gophercloud/v2/openstack/loadbalancer/v2/pools"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/layer3/floatingips"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/layer3/routers"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/ports"

	"github.com/Wieneo/o9s/internal/cloud"
)

// Step is one cleanup operation run before the actual delete.
type Step struct {
	Desc string
	Run  func(ctx context.Context, s *cloud.Session) error
}

// Impact lists resources that survive the delete but are affected by it.
type Impact struct {
	What  string // e.g. "will be disassociated"
	Edge  string // e.g. "Floating IPs"
	Items []Resource
}

// Blocker is something that prevents the delete and that o9s will not
// remove automatically (e.g. a server still plugged into a network).
type Blocker struct {
	Res Resource
	Why string
}

// DeletePlan describes everything a delete involves.
type DeletePlan struct {
	Target    Resource
	Steps     []Step
	Final     func(ctx context.Context, s *cloud.Session) error // overrides the kind's delete action
	FinalDesc string
	Impacts   []Impact
	Blockers  []Blocker
	Notes     []string
	Problems  []string // lookups that failed; the plan may be incomplete
}

func (p DeletePlan) Blocked() bool { return len(p.Blockers) > 0 }

// PlanDelete works out cleanup steps, blockers and impacts of deleting r.
func PlanDelete(ctx context.Context, s *cloud.Session, r Resource) (DeletePlan, error) {
	sp := SpecFor(r.Kind)
	if sp == nil || r.Missing {
		return DeletePlan{}, fmt.Errorf("%s cannot be deleted", r.Kind)
	}
	if _, ok := sp.Action("delete", r); !ok {
		return DeletePlan{}, fmt.Errorf("%s %s cannot be deleted from o9s", r.Kind, r.Display())
	}
	plan := DeletePlan{Target: r}
	var (
		mu sync.Mutex
		wg sync.WaitGroup
	)
	if sp.PlanDelete != nil {
		wg.Go(func() {
			kp, err := sp.PlanDelete(ctx, s, r)
			mu.Lock()
			defer mu.Unlock()
			plan.Steps, plan.Final, plan.FinalDesc = kp.Steps, kp.Final, kp.FinalDesc
			plan.Blockers = append(plan.Blockers, kp.Blockers...)
			plan.Impacts = append(plan.Impacts, kp.Impacts...)
			plan.Notes = append(plan.Notes, kp.Notes...)
			if err != nil {
				plan.Problems = append(plan.Problems, ShortError(err))
			}
		})
	}
	impacts := make([]*Impact, len(sp.Edges))
	for i, e := range sp.Edges {
		if e.OnDelete == "" {
			continue
		}
		wg.Go(func() {
			items, err := e.Resolve(ctx, s, r)
			items = slices.DeleteFunc(items, func(x Resource) bool { return x.Missing || x.Ref() == r.Ref() })
			if len(items) > 0 {
				impacts[i] = &Impact{What: e.OnDelete, Edge: e.Name, Items: items}
			}
			if err != nil && !(e.Quiet && IsForbidden(err)) {
				mu.Lock()
				plan.Problems = append(plan.Problems, e.Name+": "+ShortError(err))
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	for _, im := range impacts {
		if im != nil {
			plan.Impacts = append(plan.Impacts, *im)
		}
	}
	return plan, nil
}

// Execute runs the cleanup steps and the delete. progress receives status
// lines. A 404 on the final delete after cleanup counts as success (e.g. a
// router interface port disappears with its interface).
func (p DeletePlan) Execute(ctx context.Context, s *cloud.Session, progress func(string)) error {
	if p.Blocked() {
		return errors.New("blocked by resources that must be removed first")
	}
	for i, st := range p.Steps {
		progress(fmt.Sprintf("%s: step %d/%d – %s", p.Target.Display(), i+1, len(p.Steps), st.Desc))
		if err := st.Run(ctx, s); err != nil {
			return fmt.Errorf("%s: %s", st.Desc, ShortError(err))
		}
	}
	progress(fmt.Sprintf("deleting %s", p.Target.Display()))
	final := p.Final
	if final == nil {
		act, ok := SpecFor(p.Target.Kind).Action("delete", p.Target)
		if !ok {
			return errors.New("delete not supported")
		}
		final = func(ctx context.Context, s *cloud.Session) error { return act.Run(ctx, s, p.Target) }
	}
	err := final(ctx, s)
	if IsNotFound(err) && len(p.Steps) > 0 {
		return nil
	}
	return err
}

// pollInterval is how often waits re-check state.
var pollInterval = 2 * time.Second

// waitUntil polls cond until it reports done, fails or ctx expires.
func waitUntil(ctx context.Context, cond func(context.Context) (bool, error)) error {
	for {
		done, err := cond(ctx)
		if err != nil || done {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

// --- kind specific plans -------------------------------------------------------------------

func describePort(p portFull) string {
	ips := strings.Join(fixedIPs(p.Port), ", ")
	if p.Name != "" {
		return fmt.Sprintf("%s (%s)", p.Name, ips)
	}
	return ips
}

func routerNames(ctx context.Context, s *cloud.Session, ids []string) map[string]string {
	names := map[string]string{}
	res, _ := fetch(ctx, s, KindRouter, ids...)
	for _, r := range res {
		names[r.ID] = r.Display()
	}
	return names
}

func disassociateStep(fip floatingips.FloatingIP, why string) Step {
	return Step{
		Desc: fmt.Sprintf("disassociate floating IP %s from %s (%s)", fip.FloatingIP, fip.FixedIP, why),
		Run: func(ctx context.Context, s *cloud.Session) error {
			c, err := s.Network(ctx)
			if err != nil {
				return err
			}
			return floatingips.Update(ctx, c, fip.ID, floatingips.UpdateOpts{PortID: new(string)}).Err
		},
	}
}

// foreign reports whether owner is a project other than the one being
// cleaned up. Resources of other projects are never changed automatically.
func foreign(project, owner string) bool { return project != "" && owner != "" && owner != project }

// portScope says what is being deleted when ports are cleaned up.
type portScope struct {
	project string // project of the resource being deleted
	subnet  string // set when deleting a subnet: only its IPs and interfaces go
}

// interfaceSteps removes a router interface. Neutron refuses that while
// floating IPs are routed through it, so those are disassociated first –
// unless they belong to another project, which blocks the plan instead.
// seen deduplicates floating IPs across several interfaces of one plan.
func interfaceSteps(ctx context.Context, s *cloud.Session, rt Resource, p portFull, sc portScope, seen map[string]bool, plan *DeletePlan) []Step {
	cidrs, _ := subnetCIDRs(ctx, s)
	var nets []*net.IPNet
	for _, ip := range p.FixedIPs {
		if sc.subnet != "" && ip.SubnetID != sc.subnet {
			continue
		}
		if _, n, err := net.ParseCIDR(cidrs[ip.SubnetID]); err == nil {
			nets = append(nets, n)
		}
	}
	var steps []Step
	fips, _ := floatingIPsWhere(ctx, s, floatingips.ListOpts{RouterID: rt.ID})
	for _, f := range fips {
		fip := f.Raw.(floatingips.FloatingIP)
		ip := net.ParseIP(fip.FixedIP)
		if fip.PortID == "" || ip == nil || seen[fip.ID] || !slices.ContainsFunc(nets, func(n *net.IPNet) bool { return n.Contains(ip) }) {
			continue
		}
		seen[fip.ID] = true
		if foreign(sc.project, fip.ProjectID) {
			plan.Blockers = append(plan.Blockers, Blocker{Res: f, Why: "floating IP of another project is routed through router " + rt.Display()})
			continue
		}
		steps = append(steps, disassociateStep(fip, "it is routed through this interface"))
	}
	if sc.subnet != "" {
		return append(steps, Step{
			Desc: fmt.Sprintf("remove the interface for this subnet from router %s", rt.Display()),
			Run: func(ctx context.Context, s *cloud.Session) error {
				c, err := s.Network(ctx)
				if err != nil {
					return err
				}
				return routers.RemoveInterface(ctx, c, rt.ID, routers.RemoveInterfaceOpts{SubnetID: sc.subnet}).Err
			},
		})
	}
	return append(steps, removeInterfaceStep(rt.ID, rt.Display(), p))
}

func removeInterfaceStep(routerID, routerName string, p portFull) Step {
	return Step{
		Desc: fmt.Sprintf("remove interface %s from router %s", describePort(p), routerName),
		Run: func(ctx context.Context, s *cloud.Session) error {
			c, err := s.Network(ctx)
			if err != nil {
				return err
			}
			return routers.RemoveInterface(ctx, c, routerID, routers.RemoveInterfaceOpts{PortID: p.ID}).Err
		},
	}
}

func clearGatewayStep(routerID, routerName string) Step {
	return Step{
		Desc: fmt.Sprintf("clear the external gateway of router %s", routerName),
		Run: func(ctx context.Context, s *cloud.Session) error {
			c, err := s.Network(ctx)
			if err != nil {
				return err
			}
			return routers.Update(ctx, c, routerID, routers.UpdateOpts{GatewayInfo: &routers.GatewayInfo{}}).Err
		},
	}
}

func deletePortStep(p portFull, why string) Step {
	return Step{
		Desc: fmt.Sprintf("delete %s port %s", why, describePort(p)),
		Run: func(ctx context.Context, s *cloud.Session) error {
			c, err := s.Network(ctx)
			if err != nil {
				return err
			}
			err = ports.Delete(ctx, c, p.ID).ExtractErr()
			if IsNotFound(err) {
				return nil
			}
			return err
		},
	}
}

// autoPortOwners are managed by Neutron/OVN and disappear on their own.
var autoPortOwners = []string{"network:dhcp", "network:distributed", "network:router_ha_interface", "network:router_centralized_snat"}

func removeIPStep(p portFull, subnet string) Step {
	var keep []ports.IP
	for _, ip := range p.FixedIPs {
		if ip.SubnetID != subnet {
			keep = append(keep, ip)
		}
	}
	return Step{
		Desc: fmt.Sprintf("remove this subnet's IP from port %s (the port keeps its other IPs)", describePort(p)),
		Run: func(ctx context.Context, s *cloud.Session) error {
			c, err := s.Network(ctx)
			if err != nil {
				return err
			}
			return ports.Update(ctx, c, p.ID, ports.UpdateOpts{FixedIPs: keep}).Err
		},
	}
}

// planPorts classifies the ports that keep a network or subnet in use.
// Only resources of the same project are changed; everything else blocks.
func planPorts(ctx context.Context, s *cloud.Session, ps []portFull, sc portScope) (plan DeletePlan) {
	var routerIDs []string
	for _, p := range ps {
		if slices.Contains(routerInterfaceOwners, p.DeviceOwner) || p.DeviceOwner == "network:router_gateway" {
			routerIDs = append(routerIDs, p.DeviceID)
		}
	}
	routersByID := map[string]Resource{}
	if res, err := fetch(ctx, s, KindRouter, routerIDs...); err == nil {
		for _, r := range res {
			routersByID[r.ID] = r
		}
	}
	router := func(id string) (Resource, string) {
		rt, ok := routersByID[id]
		switch {
		case !ok || rt.Missing:
			return Missing(KindRouter, id), "router not visible to you (another project?)"
		case foreign(sc.project, rt.ProjectID):
			return rt, "router of another project"
		}
		return rt, ""
	}
	multi := func(p portFull) bool { return sc.subnet != "" && len(p.FixedIPs) > 1 }
	seenDevice, seenFIP := map[string]bool{}, map[string]bool{}
	for _, p := range ps {
		owner := p.DeviceOwner
		switch {
		case slices.Contains(autoPortOwners, owner):
		case slices.Contains(routerInterfaceOwners, owner):
			if rt, why := router(p.DeviceID); why != "" {
				plan.Blockers = append(plan.Blockers, Blocker{Res: rt, Why: why + " has an interface here (" + describePort(p) + ")"})
			} else {
				plan.Steps = append(plan.Steps, interfaceSteps(ctx, s, rt, p, sc, seenFIP, &plan)...)
			}
		case owner == "network:router_gateway":
			if rt, why := router(p.DeviceID); why != "" {
				plan.Blockers = append(plan.Blockers, Blocker{Res: rt, Why: why + " uses this as its external gateway"})
			} else {
				plan.Steps = append(plan.Steps, clearGatewayStep(rt.ID, rt.Display()))
			}
		case foreign(sc.project, p.ProjectID):
			plan.Blockers = append(plan.Blockers, Blocker{Res: portRes(p), Why: "port of another project – not touched automatically"})
		case owner == "" && p.DeviceID == "" && multi(p):
			plan.Steps = append(plan.Steps, removeIPStep(p, sc.subnet))
		case owner == "" && p.DeviceID == "":
			plan.Steps = append(plan.Steps, deletePortStep(p, "unused"))
		case seenDevice[p.DeviceID]:
		default:
			seenDevice[p.DeviceID] = true
			dev, err := portDevice(ctx, s, p.Port)
			switch {
			case err != nil:
				plan.Problems = append(plan.Problems, ShortError(err))
				plan.Blockers = append(plan.Blockers, Blocker{Res: portRes(p), Why: "could not check its device: " + ShortError(err)})
			case len(dev) == 1 && dev[0].Missing && strings.HasPrefix(owner, "compute:"):
				// Same project, and the server 404s: the port really is orphaned.
				plan.Steps = append(plan.Steps, deletePortStep(p, "orphaned (its server is gone)"))
			case len(dev) == 1 && !dev[0].Missing:
				plan.Blockers = append(plan.Blockers, Blocker{Res: dev[0], Why: "has a port here (" + describePort(p) + ")"})
			default:
				plan.Blockers = append(plan.Blockers, Blocker{Res: portRes(p), Why: "port in use by " + owner})
			}
		}
	}
	return plan
}

func planNetwork(ctx context.Context, s *cloud.Session, r Resource) (DeletePlan, error) {
	ps, err := portsRaw(ctx, s, ports.ListOpts{NetworkID: r.ID})
	if err != nil {
		return DeletePlan{}, err
	}
	plan := planPorts(ctx, s, ps, portScope{project: r.ProjectID})
	if n := len(r.Raw.(networkFull).Subnets); n > 0 {
		plan.Notes = append(plan.Notes, fmt.Sprintf("its %d subnet(s) are deleted with it", n))
	}
	return plan, nil
}

func planSubnet(ctx context.Context, s *cloud.Session, r Resource) (DeletePlan, error) {
	ps, err := portsRaw(ctx, s, ports.ListOpts{FixedIPs: []ports.FixedIPOpts{{SubnetID: r.ID}}})
	if err != nil {
		return DeletePlan{}, err
	}
	return planPorts(ctx, s, ps, portScope{project: r.ProjectID, subnet: r.ID}), nil
}

func planRouter(ctx context.Context, s *cloud.Session, r Resource) (DeletePlan, error) {
	var plan DeletePlan
	fips, err := floatingIPsWhere(ctx, s, floatingips.ListOpts{RouterID: r.ID})
	if err != nil {
		return plan, err
	}
	for _, f := range fips {
		fip := f.Raw.(floatingips.FloatingIP)
		switch {
		case fip.PortID == "":
		case foreign(r.ProjectID, fip.ProjectID):
			plan.Blockers = append(plan.Blockers, Blocker{Res: f, Why: "floating IP of another project is routed through this router"})
		default:
			plan.Steps = append(plan.Steps, disassociateStep(fip, "it is routed through this router"))
		}
	}
	ps, err := portsRaw(ctx, s, ports.ListOpts{DeviceID: r.ID})
	if err != nil {
		return plan, err
	}
	for _, p := range ps {
		if slices.Contains(routerInterfaceOwners, p.DeviceOwner) {
			plan.Steps = append(plan.Steps, removeInterfaceStep(r.ID, r.Display(), p))
		}
	}
	return plan, nil
}

func planSecGroup(ctx context.Context, s *cloud.Session, r Resource) (DeletePlan, error) {
	var plan DeletePlan
	if r.Name == "default" {
		plan.Blockers = append(plan.Blockers, Blocker{Res: r, Why: "the default security group of a project cannot be deleted"})
		return plan, nil
	}
	ps, err := portsRaw(ctx, s, ports.ListOpts{SecurityGroups: []string{r.ID}})
	if err != nil {
		return plan, err
	}
	srv, _ := serverNames(ctx, s)
	for _, p := range ps {
		if foreign(r.ProjectID, p.ProjectID) {
			plan.Blockers = append(plan.Blockers, Blocker{Res: portRes(p), Why: "port of another project uses this group – not touched automatically"})
			continue
		}
		remaining := slices.DeleteFunc(slices.Clone(p.SecurityGroups), func(id string) bool { return id == r.ID })
		where := describePort(p)
		if n := srv[p.DeviceID]; n != "" {
			where += " of server " + n
		}
		if len(remaining) == 0 {
			where += " – the port is left without any security group (with port security on, all traffic is dropped)"
		}
		plan.Steps = append(plan.Steps, Step{
			Desc: "remove it from port " + where,
			Run: func(ctx context.Context, s *cloud.Session) error {
				c, err := s.Network(ctx)
				if err != nil {
					return err
				}
				return ports.Update(ctx, c, p.ID, ports.UpdateOpts{SecurityGroups: &remaining}).Err
			},
		})
	}
	return plan, nil
}

func planVolume(ctx context.Context, s *cloud.Session, r Resource) (DeletePlan, error) {
	var plan DeletePlan
	v := r.Raw.(volumes.Volume)
	names, _ := serverNames(ctx, s)
	var staleServers []string
	live := 0
	for _, a := range v.Attachments {
		if srv, _ := fetch(ctx, s, KindServer, a.ServerID); len(srv) == 1 && srv[0].Missing {
			staleServers = append(staleServers, Short(a.ServerID))
			continue
		}
		live++
	}
	switch {
	case len(staleServers) > 0 && live == 0:
		// Nova can't detach from a server that is gone: clear Cinder's record.
		plan.Steps = append(plan.Steps, resetVolumeStep(
			fmt.Sprintf("clear the stale attachment to deleted server %s: reset to available/detached (admin)", strings.Join(staleServers, ", ")),
			volumes.ResetStatusOpts{Status: "available", AttachStatus: "detached"}, r.ID))
	case len(staleServers) > 0:
		plan.Notes = append(plan.Notes, "stale attachment to deleted server "+strings.Join(staleServers, ", ")+" – use Force detach if the delete fails")
	case len(v.Attachments) == 0:
		if why, ok := stuck(v.Status, v.UpdatedAt); ok {
			plan.Steps = append(plan.Steps, resetVolumeStep("reset state to error – "+why+" (admin)", volumes.ResetStatusOpts{Status: "error"}, r.ID))
		}
	}
	for _, a := range v.Attachments {
		if slices.Contains(staleServers, Short(a.ServerID)) {
			continue
		}
		server := nameOr(names, a.ServerID)
		if v.Bootable == "true" && (strings.HasSuffix(a.Device, "da") || a.Device == "") {
			srv, _ := fetch(ctx, s, KindServer, a.ServerID)
			b := Blocker{Res: Missing(KindServer, a.ServerID), Why: "boots from this volume – delete the server first"}
			if len(srv) == 1 {
				b.Res = srv[0]
			}
			plan.Blockers = append(plan.Blockers, b)
			continue
		}
		plan.Steps = append(plan.Steps, Step{
			Desc: fmt.Sprintf("detach from server %s (%s) and wait until available", server, a.Device),
			Run: func(ctx context.Context, s *cloud.Session) error {
				c, err := s.Compute(ctx)
				if err != nil {
					return err
				}
				if err := volumeattach.Delete(ctx, c, a.ServerID, r.ID).ExtractErr(); err != nil && !IsNotFound(err) {
					return err
				}
				bs, err := s.BlockStorage(ctx)
				if err != nil {
					return err
				}
				return waitUntil(ctx, func(ctx context.Context) (bool, error) {
					cur, err := volumes.Get(ctx, bs, r.ID).Extract()
					if err != nil {
						return false, err
					}
					if strings.HasPrefix(cur.Status, "error") {
						return false, fmt.Errorf("volume went to %s", cur.Status)
					}
					return cur.Status == "available", nil
				})
			},
		})
	}
	snaps, err := snapshotsWhere(ctx, s, snapshots.ListOpts{VolumeID: r.ID, AllTenants: s.AllProjects()})
	if err != nil {
		plan.Problems = append(plan.Problems, "snapshots: "+ShortError(err))
	}
	for _, sn := range snaps {
		// Snapshots are data of their own: never deleted implicitly.
		plan.Blockers = append(plan.Blockers, Blocker{Res: sn, Why: "snapshot of this volume – delete it explicitly first if it is no longer needed"})
	}
	return plan, nil
}

func planPort(ctx context.Context, s *cloud.Session, r Resource) (DeletePlan, error) {
	var plan DeletePlan
	p := r.Raw.(portFull)
	owner := p.DeviceOwner
	switch {
	case slices.Contains(routerInterfaceOwners, owner):
		rts, _ := fetch(ctx, s, KindRouter, p.DeviceID)
		if len(rts) != 1 || rts[0].Missing || foreign(r.ProjectID, rts[0].ProjectID) {
			plan.Blockers = append(plan.Blockers, Blocker{Res: Missing(KindRouter, p.DeviceID), Why: "interface of a router you cannot change (another project?)"})
			if len(rts) == 1 && !rts[0].Missing {
				plan.Blockers[len(plan.Blockers)-1].Res = rts[0]
			}
			break
		}
		plan.Steps = append(plan.Steps, interfaceSteps(ctx, s, rts[0], p, portScope{project: r.ProjectID}, map[string]bool{}, &plan)...)
	case owner == "network:router_gateway":
		rts, _ := fetch(ctx, s, KindRouter, p.DeviceID)
		if len(rts) != 1 || rts[0].Missing || foreign(s.ProjectID, rts[0].ProjectID) && !s.AllProjects() {
			plan.Blockers = append(plan.Blockers, Blocker{Res: Missing(KindRouter, p.DeviceID), Why: "gateway of a router you cannot change (another project?)"})
			break
		}
		plan.Steps = append(plan.Steps, clearGatewayStep(rts[0].ID, rts[0].Display()))
	case owner == "Octavia" || owner == "network:floatingip":
		dev, err := portDevice(ctx, s, p.Port)
		if err != nil {
			return plan, err
		}
		for _, d := range dev {
			plan.Blockers = append(plan.Blockers, Blocker{Res: d, Why: "owns this port – delete the " + kindName(d.Kind) + " instead"})
		}
	case slices.Contains(autoPortOwners, owner):
		plan.Notes = append(plan.Notes, "this port is managed by Neutron and will be recreated")
	case strings.HasPrefix(owner, "compute:"):
		dev, err := portDevice(ctx, s, p.Port)
		if err == nil && len(dev) == 1 && !dev[0].Missing {
			plan.Impacts = append(plan.Impacts, Impact{What: "loses this network interface", Edge: "Server", Items: dev})
		}
	}
	return plan, nil
}

func planLoadBalancer(ctx context.Context, s *cloud.Session, r Resource) (DeletePlan, error) {
	var plan DeletePlan
	ls, err := listenersWhere(ctx, s, listeners.ListOpts{LoadbalancerID: r.ID})
	if err != nil {
		return plan, err
	}
	ps, err := poolsWhere(ctx, s, pools.ListOpts{LoadbalancerID: r.ID})
	if err != nil {
		return plan, err
	}
	if len(ls) == 0 && len(ps) == 0 {
		return plan, nil
	}
	plan.FinalDesc = fmt.Sprintf("delete the load balancer together with its %d listener(s) and %d pool(s) incl. members and health monitors (cascade)",
		len(ls), len(ps))
	plan.Final = func(ctx context.Context, s *cloud.Session) error {
		c, err := s.LoadBalancer(ctx)
		if err != nil {
			return err
		}
		return loadbalancers.Delete(ctx, c, r.ID, loadbalancers.DeleteOpts{Cascade: true}).ExtractErr()
	}
	return plan, nil
}

func planImage(_ context.Context, _ *cloud.Session, r Resource) (DeletePlan, error) {
	var plan DeletePlan
	if r.Raw.(images.Image).Protected {
		plan.Blockers = append(plan.Blockers, Blocker{Res: r, Why: "the image is protected – remove the protection explicitly first (actions → Unprotect)"})
	}
	return plan, nil
}

// planServer lists what happens to attached volumes: Nova deletes those
// attached with delete_on_termination (typical for boot-from-volume).
func planServer(ctx context.Context, s *cloud.Session, r Resource) (DeletePlan, error) {
	var plan DeletePlan
	c, err := s.Compute(ctx)
	if err != nil {
		return plan, err
	}
	// ExtractInto already unwraps the "server" key.
	var srv struct {
		Volumes []struct {
			ID                  string `json:"id"`
			DeleteOnTermination bool   `json:"delete_on_termination"`
		} `json:"os-extended-volumes:volumes_attached"`
	}
	if err := servers.Get(ctx, c, r.ID).ExtractInto(&srv); err != nil {
		return plan, err
	}
	var deleted, kept []string
	for _, v := range srv.Volumes {
		if v.DeleteOnTermination {
			deleted = append(deleted, v.ID)
		} else {
			kept = append(kept, v.ID)
		}
	}
	if vols, _ := fetch(ctx, s, KindVolume, deleted...); len(vols) > 0 {
		plan.Impacts = append(plan.Impacts, Impact{What: "are DELETED with the server (delete_on_termination)", Edge: "Volumes", Items: vols})
	}
	if vols, _ := fetch(ctx, s, KindVolume, kept...); len(vols) > 0 {
		plan.Impacts = append(plan.Impacts, Impact{What: "are detached and kept", Edge: "Volumes", Items: vols})
	}
	return plan, nil
}

func kindName(k Kind) string {
	switch k {
	case KindLoadBalancer:
		return "load balancer"
	case KindFloatingIP:
		return "floating IP"
	case KindSecGroup:
		return "security group"
	}
	return string(k)
}

func init() { finalizers = append(finalizers, installPlans) }

// installPlans wires the kind plans and delete impacts into the specs. It
// runs via finalize, so it must use the registry directly (not SpecFor).
func installPlans() {
	plans := map[Kind]func(context.Context, *cloud.Session, Resource) (DeletePlan, error){
		KindNetwork:      planNetwork,
		KindSubnet:       planSubnet,
		KindRouter:       planRouter,
		KindSecGroup:     planSecGroup,
		KindVolume:       planVolume,
		KindPort:         planPort,
		KindLoadBalancer: planLoadBalancer,
		KindImage:        planImage,
		KindServer:       planServer,
	}
	for k, fn := range plans {
		registry[k].PlanDelete = fn
	}
	// Impacts on things that survive the delete.
	onDelete := map[Kind]map[string]string{
		KindServer: {
			"Floating IPs":    "are disassociated if Nova created the port (such ports are deleted with the server)",
			"Amphora":         "loses its VM – Octavia will fail over the load balancer",
			"LB pool members": "keep pointing at the deleted server's address",
		},
		KindImage:         {"Servers": "were booted from it (rebuild/evacuate may fail)"},
		KindPort:          {"Floating IPs": "are disassociated"},
		KindFloatingIP:    {"Attached to": "loses this public IP"},
		KindLoadBalancer:  {"Floating IPs": "are disassociated (the VIP port is deleted)", "Amphorae": "are deleted together with their VMs"},
		KindPool:          {"Members": "are deleted with the pool", "Listeners": "lose this pool"},
		KindHealthMonitor: {"Pools": "lose health checking"},
		KindSecGroup:      {"Servers": "lose these firewall rules"},
		KindNetwork:       {"Load balancers": "have their VIP here"},
		KindSubnet:        {"Load balancers": "have their VIP here"},
		KindRouter:        {"Subnets": "lose their route to the outside"},
		KindFlavor:        {},
	}
	for k, m := range onDelete {
		sp := registry[k]
		for i := range sp.Edges {
			if what, ok := m[sp.Edges[i].Name]; ok {
				sp.Edges[i].OnDelete = what
			}
		}
	}
}
