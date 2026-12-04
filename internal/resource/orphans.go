package resource

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/snapshots"
	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/volumes"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	"github.com/gophercloud/gophercloud/v2/openstack/loadbalancer/v2/amphorae"
	"github.com/gophercloud/gophercloud/v2/openstack/loadbalancer/v2/loadbalancers"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/layer3/floatingips"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/security/groups"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/security/rules"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/ports"

	"github.com/Wieneo/o9s/internal/cloud"
)

// stuckAfter is how long a PENDING_* load balancer may stay pending before
// it is reported.
const stuckAfter = 15 * time.Minute

// Orphans finds leftovers and broken resources in the current scope:
// unattached floating IPs and volumes, ports without (existing) devices,
// unused security groups, routers without interfaces, load balancers,
// servers and amphorae in error, and resources of Kubernetes clusters that
// no longer exist. Each result's Note explains why it is listed.
func Orphans(ctx context.Context, s *cloud.Session) ([]Resource, error) {
	var (
		mu       sync.Mutex
		found    = map[Ref]*Resource{}
		order    []Ref
		problems []string
	)
	report := func(r Resource, why string) {
		mu.Lock()
		defer mu.Unlock()
		if f, ok := found[r.Ref()]; ok {
			f.Note += "; " + why
			return
		}
		r.Note = why
		found[r.Ref()] = &r
		order = append(order, r.Ref())
	}
	list := func(k Kind) func(context.Context) ([]Resource, error) {
		return func(ctx context.Context) ([]Resource, error) { return quiet(listed(ctx, s, k)) }
	}

	var (
		srv, fips, vols, sgs, rts, lbs []Resource
		ps                             []portFull
	)
	fetchers := map[*[]Resource]Kind{&srv: KindServer, &fips: KindFloatingIP, &vols: KindVolume, &sgs: KindSecGroup, &rts: KindRouter, &lbs: KindLoadBalancer}
	var wg sync.WaitGroup
	for dst, k := range fetchers {
		wg.Go(func() {
			res, err := list(k)(ctx)
			*dst = res
			if err != nil {
				mu.Lock()
				problems = append(problems, string(k)+": "+ShortError(err))
				mu.Unlock()
			}
		})
	}
	wg.Go(func() {
		var err error
		ps, err = portsRaw(ctx, s, ports.ListOpts{ProjectID: projectFilter(s)})
		if err != nil {
			mu.Lock()
			problems = append(problems, "ports: "+ShortError(err))
			mu.Unlock()
		}
	})
	wg.Wait()

	serverIDs := map[string]bool{}
	for _, r := range srv {
		serverIDs[r.ID] = true
		if strings.EqualFold(r.Status, "ERROR") {
			report(r, "server in ERROR state")
		}
	}
	for _, r := range fips {
		if r.Raw.(floatingips.FloatingIP).PortID == "" {
			report(r, "unattached floating IP")
		}
	}
	volByID := map[string]Resource{}
	var staleChecks []func(context.Context) ([]Resource, error)
	for _, r := range vols {
		v := r.Raw.(volumes.Volume)
		volByID[v.ID] = r
		if why, ok := stuck(v.Status, v.UpdatedAt); ok {
			report(r, why)
		}
		switch {
		case v.Status == "available":
			report(r, "unattached volume (may still hold data)")
		case strings.HasPrefix(v.Status, "error"):
			report(r, "volume in "+v.Status+" state")
		}
		for _, a := range v.Attachments {
			if !serverIDs[a.ServerID] {
				staleChecks = append(staleChecks, func(ctx context.Context) ([]Resource, error) {
					if _, err := SpecFor(KindServer).Get(ctx, s, Ref{Kind: KindServer, ID: a.ServerID}); IsNotFound(err) {
						report(r, "attached to deleted server "+Short(a.ServerID))
					}
					return nil, nil
				})
			}
		}
	}
	_, _ = gather(ctx, staleChecks...)
	// Nova and Cinder disagreeing about an attachment.
	for _, r := range srv {
		for _, av := range r.Raw.(servers.Server).AttachedVolumes {
			if vr, ok := volByID[av.ID]; ok && vr.Raw.(volumes.Volume).Status == "available" {
				report(vr, "server "+r.Display()+" still lists it as attached (Nova/Cinder out of sync)")
			}
		}
	}
	if snaps, err := quiet(listed(ctx, s, KindSnapshot)); err == nil {
		for _, r := range snaps {
			sn := r.Raw.(snapshots.Snapshot)
			if why, ok := stuck(sn.Status, sn.UpdatedAt); ok {
				report(r, why)
			} else if strings.HasPrefix(sn.Status, "error") {
				report(r, "snapshot in "+sn.Status+" state")
			}
		}
	}
	usedSG := map[string]bool{}
	routerHasInterface := map[string]bool{}
	// IPs used as virtual IPs through allowed-address-pairs (e.g. keepalived):
	// ports reserving them have no device on purpose.
	vipIPs := map[string]bool{}
	for _, p := range ps {
		for _, pair := range p.AllowedAddressPairs {
			vipIPs[strings.Split(pair.IPAddress, "/")[0]] = true
		}
	}
	var confirm []func(context.Context) ([]Resource, error)
	for _, p := range ps {
		for _, sg := range p.SecurityGroups {
			usedSG[sg] = true
		}
		switch {
		case slices.Contains(routerInterfaceOwners, p.DeviceOwner):
			routerHasInterface[p.DeviceID] = true
		case p.DeviceID == "" && p.DeviceOwner == "":
			if !slices.ContainsFunc(fixedIPs(p.Port), func(ip string) bool { return vipIPs[ip] }) {
				report(portRes(p), "port without device")
			}
		case strings.HasPrefix(p.DeviceOwner, "compute:") && !serverIDs[p.DeviceID] && (s.IsAdmin() || p.ProjectID == s.ProjectID):
			// Non-admins cannot see other projects' servers: only own ports are checked.
			// The server may live in another project: confirm it is really gone.
			confirm = append(confirm, func(ctx context.Context) ([]Resource, error) {
				if _, err := SpecFor(KindServer).Get(ctx, s, Ref{Kind: KindServer, ID: p.DeviceID}); IsNotFound(err) {
					report(portRes(p), "port of a deleted server")
				}
				return nil, nil
			})
		}
	}
	_, _ = gather(ctx, confirm...)
	for _, r := range sgs {
		g := r.Raw.(groups.SecGroup)
		if usedSG[g.ID] || g.Name == "default" {
			continue
		}
		referenced := slices.ContainsFunc(sgs, func(o Resource) bool {
			return slices.ContainsFunc(o.Raw.(groups.SecGroup).Rules, func(rule rules.SecGroupRule) bool { return rule.RemoteGroupID == g.ID && o.ID != g.ID })
		})
		if !referenced {
			report(r, "security group not used by any port")
		}
	}
	for _, r := range rts {
		if !routerHasInterface[r.ID] {
			report(r, "router without interfaces")
		}
	}
	var lbIDs []string
	for _, r := range lbs {
		lb := r.Raw.(loadbalancers.LoadBalancer)
		lbIDs = append(lbIDs, lb.ID)
		switch {
		case lb.ProvisioningStatus == "ERROR":
			report(r, "load balancer provisioning ERROR")
		case strings.HasPrefix(lb.ProvisioningStatus, "PENDING") && time.Since(lb.UpdatedAt) > stuckAfter:
			report(r, fmt.Sprintf("stuck in %s since %s", lb.ProvisioningStatus, Age(lb.UpdatedAt)))
		case lb.OperatingStatus == "ERROR":
			report(r, "load balancer operating status ERROR (all members down?)")
		}
	}

	// Amphorae: admin only, so failures stay quiet.
	if amps, err := listed(ctx, s, KindAmphora); err == nil {
		var fns []func(context.Context) ([]Resource, error)
		for _, r := range amps {
			a := r.Raw.(amphorae.Amphora)
			if !s.AllProjects() && !slices.Contains(lbIDs, a.LoadbalancerID) {
				continue
			}
			if a.Status == "ERROR" {
				report(r, "amphora in ERROR state")
			}
			if a.ComputeID != "" {
				fns = append(fns, func(ctx context.Context) ([]Resource, error) {
					if _, err := SpecFor(KindServer).Get(ctx, s, Ref{Kind: KindServer, ID: a.ComputeID}); IsNotFound(err) {
						report(r, "amphora's VM no longer exists")
					}
					return nil, nil
				})
			}
		}
		_, _ = gather(ctx, fns...)
	}

	// Kubernetes leftovers: resources of clusters with neither nodes nor a network here.
	alive := map[string]bool{}
	for _, list := range [][]Resource{srv, rts} {
		for _, r := range list {
			if k, ok := K8sOf(r); ok {
				alive[k.Cluster] = true
			}
		}
	}
	if nets, err := quiet(listed(ctx, s, KindNetwork)); err == nil {
		for _, r := range nets {
			if k, ok := K8sOf(r); ok {
				alive[k.Cluster] = true
			}
		}
	}
	srvCluster := map[string]string{} // server ID → cluster, for volume attribution
	for _, r := range srv {
		if k, ok := K8sOf(r); ok {
			srvCluster[r.ID] = k.Cluster
		}
	}
	for _, list := range [][]Resource{fips, vols, lbs, sgs} {
		for _, r := range list {
			if k, ok := clusterOf(r, srvCluster); ok && !alive[k.Cluster] {
				report(r, "cluster "+ShortCluster(k.Cluster)+" gone? (no nodes/network)")
			}
		}
	}

	out := make([]Resource, 0, len(order))
	for _, ref := range order {
		out = append(out, *found[ref])
	}
	slices.SortStableFunc(out, func(a, b Resource) int {
		if c := strings.Compare(string(a.Kind), string(b.Kind)); c != 0 {
			return c
		}
		return strings.Compare(a.Display(), b.Display())
	})
	var err error
	if len(problems) > 0 {
		err = fmt.Errorf("incomplete: %s", strings.Join(problems, "; "))
	}
	return out, err
}
