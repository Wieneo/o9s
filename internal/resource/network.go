package resource

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	"github.com/gophercloud/gophercloud/v2/openstack/loadbalancer/v2/loadbalancers"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/external"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/layer3/floatingips"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/layer3/routers"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/portsbinding"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/provider"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/security/groups"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/networks"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/ports"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/subnets"
	"github.com/gophercloud/gophercloud/v2/pagination"

	"github.com/Wieneo/o9s/internal/cloud"
)

type networkFull struct {
	networks.Network
	external.NetworkExternalExt
	provider.NetworkProviderExt
}

type portFull struct {
	ports.Port
	portsbinding.PortsBindingExt
}

// Router interface ports use one of these device owners.
var routerInterfaceOwners = []string{
	"network:router_interface",
	"network:router_interface_distributed",
	"network:ha_router_replicated_interface",
}

func init() {
	register(&Spec{
		Kind:    KindNetwork,
		Plural:  "networks",
		Aliases: []string{"net", "nets"},
		Columns: []string{"NAME", "ID", "STATUS", "SUBNETS", "EXTERNAL", "SHARED", "TYPE", "AGE"},
		Scoped:  true,
		List:    listNetworks,
		Get: func(ctx context.Context, s *cloud.Session, ref Ref) (Resource, error) {
			c, err := s.Network(ctx)
			if err != nil {
				return Resource{}, err
			}
			var n networkFull
			if err := networks.Get(ctx, c, ref.ID).ExtractInto(&n); err != nil {
				return Resource{}, err
			}
			cidrs, _ := subnetCIDRs(ctx, s)
			return networkRes(n, cidrs), nil
		},
		Edges: []Edge{
			{Name: "Subnets", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return fetch(ctx, s, KindSubnet, r.Raw.(networkFull).Subnets...)
			}},
			{Name: "Routers", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return routersOnPorts(ctx, s, ports.ListOpts{NetworkID: r.ID})
			}},
			{Name: "Routers (gateway)", Lazy: true, Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				if !r.Raw.(networkFull).External {
					return nil, nil
				}
				all, err := routersWhere(ctx, s, routers.ListOpts{})
				return slices.DeleteFunc(all, func(x Resource) bool {
					return x.Raw.(routers.Router).GatewayInfo.NetworkID != r.ID
				}), err
			}},
			{Name: "Load balancers", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return loadBalancersWhere(ctx, s, loadbalancers.ListOpts{VipNetworkID: r.ID})
			}},
			{Name: "Servers", Lazy: true, Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				ps, err := portsRaw(ctx, s, ports.ListOpts{NetworkID: r.ID})
				if err != nil {
					return nil, err
				}
				return devicesOf(ctx, s, ps, "compute:")
			}},
			{Name: "Ports", Lazy: true, Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return portsWhere(ctx, s, ports.ListOpts{NetworkID: r.ID})
			}},
			{Name: "Floating IPs", Lazy: true, Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				if !r.Raw.(networkFull).External {
					return nil, nil
				}
				return floatingIPsWhere(ctx, s, floatingips.ListOpts{FloatingNetworkID: r.ID, ProjectID: projectFilter(s)})
			}},
		},
		Actions: []Action{deleteAction(func(ctx context.Context, c *gophercloud.ServiceClient, r Resource) error {
			return networks.Delete(ctx, c, r.ID).ExtractErr()
		})},
	})

	register(&Spec{
		Kind:    KindSubnet,
		Plural:  "subnets",
		Aliases: []string{"sub", "subnet"},
		Columns: []string{"NAME", "ID", "NETWORK", "CIDR", "GATEWAY", "DHCP", "AGE"},
		Scoped:  true,
		List: func(ctx context.Context, s *cloud.Session) ([]Resource, error) {
			c, err := s.Network(ctx)
			if err != nil {
				return nil, err
			}
			pages, err := subnets.List(c, subnets.ListOpts{ProjectID: projectFilter(s)}).AllPages(ctx)
			if err != nil {
				return nil, err
			}
			all, err := subnets.ExtractSubnets(pages)
			if err != nil {
				return nil, err
			}
			names, _ := networkNames(ctx, s)
			out := make([]Resource, 0, len(all))
			for _, sn := range all {
				out = append(out, subnetRes(sn, names))
			}
			return out, nil
		},
		Get: func(ctx context.Context, s *cloud.Session, ref Ref) (Resource, error) {
			c, err := s.Network(ctx)
			if err != nil {
				return Resource{}, err
			}
			sn, err := subnets.Get(ctx, c, ref.ID).Extract()
			if err != nil {
				return Resource{}, err
			}
			return subnetRes(*sn, nil), nil
		},
		Edges: []Edge{
			{Name: "Network", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return fetch(ctx, s, KindNetwork, r.Raw.(subnets.Subnet).NetworkID)
			}},
			{Name: "Routers", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return routersOnPorts(ctx, s, ports.ListOpts{FixedIPs: []ports.FixedIPOpts{{SubnetID: r.ID}}})
			}},
			{Name: "Load balancers", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return loadBalancersWhere(ctx, s, loadbalancers.ListOpts{VipSubnetID: r.ID})
			}},
			{Name: "Ports", Lazy: true, Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return portsWhere(ctx, s, ports.ListOpts{FixedIPs: []ports.FixedIPOpts{{SubnetID: r.ID}}})
			}},
		},
		Actions: []Action{deleteAction(func(ctx context.Context, c *gophercloud.ServiceClient, r Resource) error {
			return subnets.Delete(ctx, c, r.ID).ExtractErr()
		})},
	})

	register(&Spec{
		Kind:    KindPort,
		Plural:  "ports",
		Aliases: []string{"port"},
		Columns: []string{"NAME", "ID", "STATUS", "NETWORK", "FIXED IPS", "DEVICE OWNER", "DEVICE", "MAC", "HOST", "AGE"},
		Scoped:  true,
		List: func(ctx context.Context, s *cloud.Session) ([]Resource, error) {
			res, err := portsWhere(ctx, s, ports.ListOpts{ProjectID: projectFilter(s)})
			if err != nil {
				return nil, err
			}
			nets, _ := networkNames(ctx, s)
			srvs, _ := serverNames(ctx, s)
			for i := range res {
				p := res[i].Raw.(portFull)
				res[i].Cells[3] = nameOr(nets, p.NetworkID)
				if strings.HasPrefix(p.DeviceOwner, "compute:") {
					res[i].Cells[6] = nameOr(srvs, p.DeviceID)
				}
			}
			return res, nil
		},
		Get: func(ctx context.Context, s *cloud.Session, ref Ref) (Resource, error) {
			c, err := s.Network(ctx)
			if err != nil {
				return Resource{}, err
			}
			var p portFull
			if err := ports.Get(ctx, c, ref.ID).ExtractInto(&p); err != nil {
				return Resource{}, err
			}
			return portRes(p), nil
		},
		Edges: []Edge{
			{Name: "Device", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return portDevice(ctx, s, r.Raw.(portFull).Port)
			}},
			{Name: "Network", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return fetch(ctx, s, KindNetwork, r.Raw.(portFull).NetworkID)
			}},
			{Name: "Subnets", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				var ids []string
				for _, ip := range r.Raw.(portFull).FixedIPs {
					ids = append(ids, ip.SubnetID)
				}
				return fetch(ctx, s, KindSubnet, ids...)
			}},
			{Name: "Floating IPs", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return floatingIPsWhere(ctx, s, floatingips.ListOpts{PortID: r.ID})
			}},
			{Name: "Security groups", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return fetch(ctx, s, KindSecGroup, r.Raw.(portFull).SecurityGroups...)
			}},
			{Name: "LB pool members", Lazy: true, Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return membersForIPs(ctx, s, r.ProjectID, fixedIPs(r.Raw.(portFull).Port))
			}},
		},
		Actions: []Action{deleteAction(func(ctx context.Context, c *gophercloud.ServiceClient, r Resource) error {
			return ports.Delete(ctx, c, r.ID).ExtractErr()
		})},
	})

	register(&Spec{
		Kind:    KindRouter,
		Plural:  "routers",
		Aliases: []string{"rt", "router"},
		Columns: []string{"NAME", "ID", "STATUS", "EXTERNAL NETWORK", "EXTERNAL IPS", "SNAT", "AGE"},
		Scoped:  true,
		List: func(ctx context.Context, s *cloud.Session) ([]Resource, error) {
			res, err := routersWhere(ctx, s, routers.ListOpts{ProjectID: projectFilter(s)})
			if err != nil {
				return nil, err
			}
			nets, _ := networkNames(ctx, s)
			for i := range res {
				res[i].Cells[3] = nameOr(nets, res[i].Cells[3])
			}
			return res, nil
		},
		Get: func(ctx context.Context, s *cloud.Session, ref Ref) (Resource, error) {
			c, err := s.Network(ctx)
			if err != nil {
				return Resource{}, err
			}
			rt, err := routers.Get(ctx, c, ref.ID).Extract()
			if err != nil {
				return Resource{}, err
			}
			return routerRes(*rt), nil
		},
		Edges: []Edge{
			{Name: "External network", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return fetch(ctx, s, KindNetwork, r.Raw.(routers.Router).GatewayInfo.NetworkID)
			}},
			{Name: "Subnets", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				ps, err := portsRaw(ctx, s, ports.ListOpts{DeviceID: r.ID})
				if err != nil {
					return nil, err
				}
				var ids []string
				for _, p := range ps {
					if slices.Contains(routerInterfaceOwners, p.DeviceOwner) {
						for _, ip := range p.FixedIPs {
							ids = append(ids, ip.SubnetID)
						}
					}
				}
				return fetch(ctx, s, KindSubnet, ids...)
			}},
			{Name: "Interfaces", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return portsWhere(ctx, s, ports.ListOpts{DeviceID: r.ID})
			}},
			{Name: "Floating IPs", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return floatingIPsWhere(ctx, s, floatingips.ListOpts{RouterID: r.ID})
			}},
		},
		Actions: []Action{deleteAction(func(ctx context.Context, c *gophercloud.ServiceClient, r Resource) error {
			return routers.Delete(ctx, c, r.ID).ExtractErr()
		})},
	})

	register(&Spec{
		Kind:    KindFloatingIP,
		Plural:  "floatingips",
		Aliases: []string{"fip", "fips", "floatingip"},
		Columns: []string{"FLOATING IP", "ID", "STATUS", "FIXED IP", "ATTACHED TO", "NETWORK", "DESCRIPTION", "AGE"},
		Scoped:  true,
		List: func(ctx context.Context, s *cloud.Session) ([]Resource, error) {
			res, err := floatingIPsWhere(ctx, s, floatingips.ListOpts{ProjectID: projectFilter(s)})
			if err != nil {
				return nil, err
			}
			nets, _ := networkNames(ctx, s)
			for i := range res {
				res[i].Cells[5] = nameOr(nets, res[i].Cells[5])
			}
			return res, nil
		},
		Get: func(ctx context.Context, s *cloud.Session, ref Ref) (Resource, error) {
			c, err := s.Network(ctx)
			if err != nil {
				return Resource{}, err
			}
			f, err := floatingips.Get(ctx, c, ref.ID).Extract()
			if err != nil {
				return Resource{}, err
			}
			return floatingIPRes(*f), nil
		},
		Edges: []Edge{
			{Name: "Attached to", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				portID := r.Raw.(floatingips.FloatingIP).PortID
				if portID == "" {
					return nil, nil
				}
				ps, err := portsRaw(ctx, s, ports.ListOpts{ID: portID})
				if err != nil || len(ps) == 0 {
					return fetch(ctx, s, KindPort, portID)
				}
				return portDevice(ctx, s, ps[0].Port)
			}},
			{Name: "Port", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return fetch(ctx, s, KindPort, r.Raw.(floatingips.FloatingIP).PortID)
			}},
			{Name: "Network", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return fetch(ctx, s, KindNetwork, r.Raw.(floatingips.FloatingIP).FloatingNetworkID)
			}},
			{Name: "Router", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return fetch(ctx, s, KindRouter, r.Raw.(floatingips.FloatingIP).RouterID)
			}},
		},
		Actions: []Action{
			{ID: "disassociate", Key: 'x', Name: "Disassociate", Verb: "Disassociating",
				When: func(r Resource) bool { return r.Raw.(floatingips.FloatingIP).PortID != "" },
				Run: networkAction(func(ctx context.Context, c *gophercloud.ServiceClient, r Resource) error {
					return floatingips.Update(ctx, c, r.ID, floatingips.UpdateOpts{PortID: new(string)}).Err
				})},
			deleteAction(func(ctx context.Context, c *gophercloud.ServiceClient, r Resource) error {
				return floatingips.Delete(ctx, c, r.ID).ExtractErr()
			}),
		},
	})

	register(&Spec{
		Kind:    KindSecGroup,
		Plural:  "securitygroups",
		Aliases: []string{"sg", "sgs", "secgroup", "secgroups"},
		Columns: []string{"NAME", "ID", "RULES", "STATEFUL", "DESCRIPTION", "AGE"},
		Scoped:  true,
		List: func(ctx context.Context, s *cloud.Session) ([]Resource, error) {
			c, err := s.Network(ctx)
			if err != nil {
				return nil, err
			}
			pages, err := groups.List(c, groups.ListOpts{ProjectID: projectFilter(s)}).AllPages(ctx)
			if err != nil {
				return nil, err
			}
			all, err := groups.ExtractGroups(pages)
			if err != nil {
				return nil, err
			}
			out := make([]Resource, 0, len(all))
			for _, g := range all {
				out = append(out, secGroupRes(g))
			}
			return out, nil
		},
		Get: func(ctx context.Context, s *cloud.Session, ref Ref) (Resource, error) {
			c, err := s.Network(ctx)
			if err != nil {
				return Resource{}, err
			}
			g, err := groups.Get(ctx, c, ref.ID).Extract()
			if err != nil {
				return Resource{}, err
			}
			return secGroupRes(*g), nil
		},
		Edges: []Edge{
			{Name: "Servers", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				ps, err := portsRaw(ctx, s, ports.ListOpts{SecurityGroups: []string{r.ID}})
				if err != nil {
					return nil, err
				}
				return devicesOf(ctx, s, ps, "compute:")
			}},
			{Name: "Ports", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return portsWhere(ctx, s, ports.ListOpts{SecurityGroups: []string{r.ID}})
			}},
			{Name: "Remote groups", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				var ids []string
				for _, rule := range r.Raw.(groups.SecGroup).Rules {
					if rule.RemoteGroupID != r.ID {
						ids = append(ids, rule.RemoteGroupID)
					}
				}
				return fetch(ctx, s, KindSecGroup, ids...)
			}},
		},
		Actions: []Action{deleteAction(func(ctx context.Context, c *gophercloud.ServiceClient, r Resource) error {
			return groups.Delete(ctx, c, r.ID).ExtractErr()
		})},
	})
}

func networkAction(fn func(ctx context.Context, c *gophercloud.ServiceClient, r Resource) error) func(context.Context, *cloud.Session, Resource) error {
	return func(ctx context.Context, s *cloud.Session, r Resource) error {
		c, err := s.Network(ctx)
		if err != nil {
			return err
		}
		return fn(ctx, c, r)
	}
}

func deleteAction(fn func(ctx context.Context, c *gophercloud.ServiceClient, r Resource) error) Action {
	return Action{ID: "delete", Key: 'd', Name: "Delete", Verb: "Deleting", Danger: true, Run: networkAction(fn)}
}

// --- networks -------------------------------------------------------------------

func listNetworks(ctx context.Context, s *cloud.Session) ([]Resource, error) {
	c, err := s.Network(ctx)
	if err != nil {
		return nil, err
	}
	list := func(opts networks.ListOptsBuilder) func(context.Context) ([]Resource, error) {
		return func(ctx context.Context) ([]Resource, error) {
			pages, err := networks.List(c, opts).AllPages(ctx)
			if err != nil {
				return nil, err
			}
			var all []networkFull
			if err := networks.ExtractNetworksInto(pages, &all); err != nil {
				return nil, err
			}
			cidrs, _ := subnetCIDRs(ctx, s)
			out := make([]Resource, 0, len(all))
			for _, n := range all {
				out = append(out, networkRes(n, cidrs))
			}
			return out, nil
		}
	}
	if s.AllProjects() {
		return gather(ctx, list(networks.ListOpts{}))
	}
	// Like `openstack network list`: own networks plus shared and external ones.
	yes := true
	return gather(ctx,
		list(networks.ListOpts{ProjectID: s.ProjectID}),
		list(networks.ListOpts{Shared: &yes}),
		list(external.ListOptsExt{ListOptsBuilder: networks.ListOpts{}, External: &yes}),
	)
}

func networkRes(n networkFull, cidrs map[string]string) Resource {
	var subs []string
	for _, id := range n.Subnets {
		if cidr := cidrs[id]; cidr != "" {
			subs = append(subs, cidr)
		} else {
			subs = append(subs, Short(id))
		}
	}
	netType := n.NetworkType
	if n.SegmentationID != "" {
		netType += "/" + n.SegmentationID
	}
	return Resource{
		Kind:      KindNetwork,
		ID:        n.ID,
		Name:      n.Name,
		Status:    n.Status,
		ProjectID: n.ProjectID,
		Created:   n.CreatedAt,
		Cells:     []string{n.Name, n.ID, n.Status, strings.Join(subs, ", "), yesNo(n.External), yesNo(n.Shared), netType, Age(n.CreatedAt)},
		Info:      strings.TrimSpace(strings.Join(subs, ", ") + map[bool]string{true: "  external", false: ""}[n.External]),
		Raw:       n,
	}
}

func subnetRes(sn subnets.Subnet, nets map[string]string) Resource {
	return Resource{
		Kind:      KindSubnet,
		ID:        sn.ID,
		Name:      sn.Name,
		ProjectID: sn.ProjectID,
		Created:   sn.CreatedAt,
		Cells:     []string{sn.Name, sn.ID, nameOr(nets, sn.NetworkID), sn.CIDR, sn.GatewayIP, yesNo(sn.EnableDHCP), Age(sn.CreatedAt)},
		Info:      sn.CIDR,
		Raw:       sn,
	}
}

// --- ports ------------------------------------------------------------------------

func portsRaw(ctx context.Context, s *cloud.Session, opts ports.ListOpts) ([]portFull, error) {
	c, err := s.Network(ctx)
	if err != nil {
		return nil, err
	}
	pages, err := ports.List(c, opts).AllPages(ctx)
	if err != nil {
		return nil, err
	}
	var all []portFull
	err = ports.ExtractPortsInto(pages, &all)
	return all, err
}

func portsWhere(ctx context.Context, s *cloud.Session, opts ports.ListOpts) ([]Resource, error) {
	all, err := portsRaw(ctx, s, opts)
	if err != nil {
		return nil, err
	}
	out := make([]Resource, 0, len(all))
	for _, p := range all {
		out = append(out, portRes(p))
	}
	return out, nil
}

func serverPorts(ctx context.Context, s *cloud.Session, serverID string) ([]portFull, error) {
	return portsRaw(ctx, s, ports.ListOpts{DeviceID: serverID})
}

func fixedIPs(p ports.Port) []string {
	var ips []string
	for _, ip := range p.FixedIPs {
		ips = append(ips, ip.IPAddress)
	}
	return ips
}

func portRes(p portFull) Resource {
	ips := strings.Join(fixedIPs(p.Port), ", ")
	return Resource{
		Kind:      KindPort,
		ID:        p.ID,
		Name:      p.Name,
		Status:    p.Status,
		ProjectID: p.ProjectID,
		Created:   p.CreatedAt,
		Cells:     []string{p.Name, p.ID, p.Status, p.NetworkID, ips, p.DeviceOwner, p.DeviceID, p.MACAddress, p.HostID, Age(p.CreatedAt)},
		Info:      strings.TrimSpace(ips + "  " + p.DeviceOwner),
		Raw:       p,
	}
}

// portDevice resolves what is plugged into a port, based on its device owner.
func portDevice(ctx context.Context, s *cloud.Session, p ports.Port) ([]Resource, error) {
	owner, id := p.DeviceOwner, p.DeviceID
	switch {
	case id == "":
		return nil, nil
	case strings.HasPrefix(owner, "compute:"):
		return fetch(ctx, s, KindServer, id)
	case strings.HasPrefix(owner, "network:router") || slices.Contains(routerInterfaceOwners, owner):
		return fetch(ctx, s, KindRouter, id)
	case owner == "network:floatingip":
		return fetch(ctx, s, KindFloatingIP, id)
	case owner == "Octavia" || strings.HasPrefix(id, "lb-"):
		// Octavia VIP ports: device_id is "lb-<load balancer id>".
		return fetch(ctx, s, KindLoadBalancer, strings.TrimPrefix(id, "lb-"))
	}
	return nil, nil
}

// devicesOf resolves the devices of ports whose owner starts with prefix.
func devicesOf(ctx context.Context, s *cloud.Session, ps []portFull, ownerPrefix string) ([]Resource, error) {
	var fns []func(context.Context) ([]Resource, error)
	seen := map[string]bool{}
	for _, p := range ps {
		if strings.HasPrefix(p.DeviceOwner, ownerPrefix) && !seen[p.DeviceID] {
			seen[p.DeviceID] = true
			fns = append(fns, func(ctx context.Context) ([]Resource, error) { return portDevice(ctx, s, p.Port) })
		}
	}
	return gather(ctx, fns...)
}

// routersOnPorts finds routers with an interface port matching opts.
func routersOnPorts(ctx context.Context, s *cloud.Session, opts ports.ListOpts) ([]Resource, error) {
	var fns []func(context.Context) ([]Resource, error)
	for _, owner := range routerInterfaceOwners {
		o := opts
		o.DeviceOwner = owner
		fns = append(fns, func(ctx context.Context) ([]Resource, error) {
			ps, err := portsRaw(ctx, s, o)
			if err != nil {
				return nil, err
			}
			return devicesOf(ctx, s, ps, owner)
		})
	}
	return gather(ctx, fns...)
}

// --- routers / floating IPs / security groups ----------------------------------------

func routersWhere(ctx context.Context, s *cloud.Session, opts routers.ListOpts) ([]Resource, error) {
	c, err := s.Network(ctx)
	if err != nil {
		return nil, err
	}
	opts.ProjectID = projectFilter(s) // no-op for project-scoped tokens, see serversWhere
	pages, err := routers.List(c, opts).AllPages(ctx)
	if err != nil {
		return nil, err
	}
	all, err := routers.ExtractRouters(pages)
	if err != nil {
		return nil, err
	}
	out := make([]Resource, 0, len(all))
	for _, rt := range all {
		out = append(out, routerRes(rt))
	}
	return out, nil
}

func routerRes(rt routers.Router) Resource {
	var ips []string
	for _, ip := range rt.GatewayInfo.ExternalFixedIPs {
		ips = append(ips, ip.IPAddress)
	}
	snat := ""
	if rt.GatewayInfo.EnableSNAT != nil {
		snat = yesNo(*rt.GatewayInfo.EnableSNAT)
	}
	return Resource{
		Kind:      KindRouter,
		ID:        rt.ID,
		Name:      rt.Name,
		Status:    rt.Status,
		ProjectID: rt.ProjectID,
		Created:   rt.CreatedAt,
		Cells:     []string{rt.Name, rt.ID, rt.Status, rt.GatewayInfo.NetworkID, strings.Join(ips, ", "), snat, Age(rt.CreatedAt)},
		Info:      strings.TrimSpace(rt.Status + "  " + strings.Join(ips, ", ")),
		Raw:       rt,
	}
}

func floatingIPsWhere(ctx context.Context, s *cloud.Session, opts floatingips.ListOpts) ([]Resource, error) {
	c, err := s.Network(ctx)
	if err != nil {
		return nil, err
	}
	pages, err := floatingips.List(c, opts).AllPages(ctx)
	if err != nil {
		return nil, err
	}
	all, err := floatingips.ExtractFloatingIPs(pages)
	if err != nil {
		return nil, err
	}
	out := make([]Resource, 0, len(all))
	for _, f := range all {
		out = append(out, floatingIPRes(f))
	}
	return out, nil
}

func floatingIPRes(f floatingips.FloatingIP) Resource {
	attached := ""
	if f.PortID != "" {
		attached = "port " + Short(f.PortID)
	}
	return Resource{
		Kind:      KindFloatingIP,
		ID:        f.ID,
		Name:      f.FloatingIP,
		Status:    f.Status,
		ProjectID: f.ProjectID,
		Created:   f.CreatedAt,
		Cells:     []string{f.FloatingIP, f.ID, f.Status, f.FixedIP, attached, f.FloatingNetworkID, f.Description, Age(f.CreatedAt)},
		Info:      strings.TrimSpace(f.Status + "  → " + map[bool]string{true: f.FixedIP, false: "unassigned"}[f.FixedIP != ""]),
		Raw:       f,
	}
}

func secGroupRes(g groups.SecGroup) Resource {
	return Resource{
		Kind:      KindSecGroup,
		ID:        g.ID,
		Name:      g.Name,
		ProjectID: g.ProjectID,
		Created:   g.CreatedAt,
		Cells:     []string{g.Name, g.ID, fmt.Sprint(len(g.Rules)), yesNo(g.Stateful), g.Description, Age(g.CreatedAt)},
		Info:      fmt.Sprintf("%d rules", len(g.Rules)),
		Raw:       g,
	}
}

// --- id → name lookups (cached) ---------------------------------------------------

func namesFrom[T any](pages pagination.Page, extract func(pagination.Page) ([]T, error), kv func(T) (string, string)) (map[string]string, error) {
	all, err := extract(pages)
	if err != nil {
		return nil, err
	}
	m := make(map[string]string, len(all))
	for _, x := range all {
		k, v := kv(x)
		m[k] = v
	}
	return m, nil
}

func networkNames(ctx context.Context, s *cloud.Session) (map[string]string, error) {
	return memo(ctx, s, "network-names", time.Minute, func(ctx context.Context) (map[string]string, error) {
		c, err := s.Network(ctx)
		if err != nil {
			return nil, err
		}
		pages, err := networks.List(c, networks.ListOpts{}).AllPages(ctx)
		if err != nil {
			return nil, err
		}
		return namesFrom(pages, networks.ExtractNetworks, func(n networks.Network) (string, string) { return n.ID, n.Name })
	})
}

func subnetCIDRs(ctx context.Context, s *cloud.Session) (map[string]string, error) {
	return memo(ctx, s, "subnet-cidrs", time.Minute, func(ctx context.Context) (map[string]string, error) {
		c, err := s.Network(ctx)
		if err != nil {
			return nil, err
		}
		pages, err := subnets.List(c, subnets.ListOpts{}).AllPages(ctx)
		if err != nil {
			return nil, err
		}
		return namesFrom(pages, subnets.ExtractSubnets, func(sn subnets.Subnet) (string, string) { return sn.ID, sn.CIDR })
	})
}

func serverNames(ctx context.Context, s *cloud.Session) (map[string]string, error) {
	if v, ok := s.Recent(listKey(s, KindServer), listTTL); ok { // servers were just listed
		names := map[string]string{}
		for _, r := range v.([]Resource) {
			names[r.ID] = r.Name
		}
		return names, nil
	}
	key := fmt.Sprintf("server-names-%v", s.AllProjects())
	return memo(ctx, s, key, 30*time.Second, func(ctx context.Context) (map[string]string, error) {
		c, err := s.Compute(ctx)
		if err != nil {
			return nil, err
		}
		pages, err := servers.ListSimple(c, servers.ListOpts{AllTenants: s.AllProjects()}).AllPages(ctx)
		if err != nil {
			return nil, err
		}
		return namesFrom(pages, servers.ExtractServers, func(sv servers.Server) (string, string) { return sv.ID, sv.Name })
	})
}
