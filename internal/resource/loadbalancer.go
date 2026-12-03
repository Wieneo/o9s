package resource

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/loadbalancer/v2/amphorae"
	"github.com/gophercloud/gophercloud/v2/openstack/loadbalancer/v2/listeners"
	"github.com/gophercloud/gophercloud/v2/openstack/loadbalancer/v2/loadbalancers"
	"github.com/gophercloud/gophercloud/v2/openstack/loadbalancer/v2/monitors"
	"github.com/gophercloud/gophercloud/v2/openstack/loadbalancer/v2/pools"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/layer3/floatingips"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/ports"

	"github.com/Wieneo/o9s/internal/cloud"
)

// amphoraQuery filters amphorae by fields gophercloud's ListOpts lacks
// (e.g. compute_id); Octavia accepts any attribute as a filter.
type amphoraQuery map[string]string

func (q amphoraQuery) ToAmphoraListQuery() (string, error) {
	v := url.Values{}
	for k, val := range q {
		v.Set(k, val)
	}
	return "?" + v.Encode(), nil
}

func init() {
	register(&Spec{
		Kind:    KindLoadBalancer,
		Plural:  "loadbalancers",
		Aliases: []string{"lb", "lbs", "loadbalancer"},
		Columns: []string{"NAME", "ID", "VIP", "PROVISIONING", "OPERATING", "PROVIDER", "AZ", "AGE"},
		Scoped:  true,
		List: func(ctx context.Context, s *cloud.Session) ([]Resource, error) {
			return loadBalancersWhere(ctx, s, loadbalancers.ListOpts{ProjectID: projectFilter(s)})
		},
		Get: func(ctx context.Context, s *cloud.Session, ref Ref) (Resource, error) {
			c, err := s.LoadBalancer(ctx)
			if err != nil {
				return Resource{}, err
			}
			lb, err := loadbalancers.Get(ctx, c, ref.ID).Extract()
			if err != nil {
				return Resource{}, err
			}
			return loadBalancerRes(*lb), nil
		},
		Edges: []Edge{
			{Name: "Listeners", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return listenersWhere(ctx, s, listeners.ListOpts{LoadbalancerID: r.ID})
			}},
			{Name: "Pools", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return poolsWhere(ctx, s, pools.ListOpts{LoadbalancerID: r.ID})
			}},
			{Name: "Amphorae", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				if p := r.Raw.(loadbalancers.LoadBalancer).Provider; p != "" && p != "amphora" && p != "octavia" {
					return nil, nil // e.g. OVN provider: no amphorae
				}
				return amphoraeWhere(ctx, s, amphorae.ListOpts{LoadbalancerID: r.ID})
			}},
			{Name: "VIP port", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return fetch(ctx, s, KindPort, r.Raw.(loadbalancers.LoadBalancer).VipPortID)
			}},
			{Name: "Floating IPs", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				port := r.Raw.(loadbalancers.LoadBalancer).VipPortID
				if port == "" {
					return nil, nil
				}
				return floatingIPsWhere(ctx, s, floatingips.ListOpts{PortID: port})
			}},
			{Name: "VIP subnet", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return fetch(ctx, s, KindSubnet, r.Raw.(loadbalancers.LoadBalancer).VipSubnetID)
			}},
			{Name: "VIP network", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return fetch(ctx, s, KindNetwork, r.Raw.(loadbalancers.LoadBalancer).VipNetworkID)
			}},
			{Name: "VIP security groups", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return fetch(ctx, s, KindSecGroup, r.Raw.(loadbalancers.LoadBalancer).VipSecGroupIDs...)
			}},
		},
		Actions: []Action{
			{ID: "failover", Key: 'f', Name: "Failover", Verb: "Failing over",
				Run: lbAction(func(ctx context.Context, c *gophercloud.ServiceClient, r Resource) error {
					return loadbalancers.Failover(ctx, c, r.ID).ExtractErr()
				})},
			// With children, the delete plan switches to a cascade delete.
			{ID: "delete", Key: 'd', Name: "Delete", Verb: "Deleting", Danger: true,
				Run: lbAction(func(ctx context.Context, c *gophercloud.ServiceClient, r Resource) error {
					return loadbalancers.Delete(ctx, c, r.ID, loadbalancers.DeleteOpts{}).ExtractErr()
				})},
		},
	})

	register(&Spec{
		Kind:    KindListener,
		Plural:  "listeners",
		Aliases: []string{"lsn", "listener"},
		Columns: []string{"NAME", "ID", "PROTOCOL", "PORT", "LOAD BALANCER", "DEFAULT POOL", "PROVISIONING", "OPERATING"},
		Scoped:  true,
		List: func(ctx context.Context, s *cloud.Session) ([]Resource, error) {
			return listenersWhere(ctx, s, listeners.ListOpts{ProjectID: projectFilter(s)})
		},
		Get: func(ctx context.Context, s *cloud.Session, ref Ref) (Resource, error) {
			c, err := s.LoadBalancer(ctx)
			if err != nil {
				return Resource{}, err
			}
			l, err := listeners.Get(ctx, c, ref.ID).Extract()
			if err != nil {
				return Resource{}, err
			}
			return listenerRes(*l), nil
		},
		Edges: []Edge{
			{Name: "Load balancer", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				var ids []string
				for _, lb := range r.Raw.(listeners.Listener).Loadbalancers {
					ids = append(ids, lb.ID)
				}
				return fetch(ctx, s, KindLoadBalancer, ids...)
			}},
			{Name: "Pools", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				l := r.Raw.(listeners.Listener)
				ids := []string{l.DefaultPoolID}
				for _, p := range l.Pools {
					ids = append(ids, p.ID)
				}
				return fetch(ctx, s, KindPool, ids...)
			}},
		},
		Actions: []Action{lbDelete(func(ctx context.Context, c *gophercloud.ServiceClient, r Resource) error {
			return listeners.Delete(ctx, c, r.ID).ExtractErr()
		})},
	})

	register(&Spec{
		Kind:    KindPool,
		Plural:  "pools",
		Aliases: []string{"pool"},
		Columns: []string{"NAME", "ID", "PROTOCOL", "ALGORITHM", "MEMBERS", "LOAD BALANCER", "PROVISIONING", "OPERATING"},
		Scoped:  true,
		List: func(ctx context.Context, s *cloud.Session) ([]Resource, error) {
			return poolsWhere(ctx, s, pools.ListOpts{ProjectID: projectFilter(s)})
		},
		Get: func(ctx context.Context, s *cloud.Session, ref Ref) (Resource, error) {
			c, err := s.LoadBalancer(ctx)
			if err != nil {
				return Resource{}, err
			}
			p, err := pools.Get(ctx, c, ref.ID).Extract()
			if err != nil {
				return Resource{}, err
			}
			return poolRes(*p), nil
		},
		Edges: []Edge{
			{Name: "Members", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				c, err := s.LoadBalancer(ctx)
				if err != nil {
					return nil, err
				}
				return membersOf(ctx, c, r.ID, pools.ListMembersOpts{})
			}},
			{Name: "Health monitor", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return fetch(ctx, s, KindHealthMonitor, r.Raw.(pools.Pool).MonitorID)
			}},
			{Name: "Listeners", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				var ids []string
				for _, l := range r.Raw.(pools.Pool).Listeners {
					ids = append(ids, l.ID)
				}
				return fetch(ctx, s, KindListener, ids...)
			}},
			{Name: "Load balancer", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				var ids []string
				for _, lb := range r.Raw.(pools.Pool).Loadbalancers {
					ids = append(ids, lb.ID)
				}
				return fetch(ctx, s, KindLoadBalancer, ids...)
			}},
		},
		Actions: []Action{lbDelete(func(ctx context.Context, c *gophercloud.ServiceClient, r Resource) error {
			return pools.Delete(ctx, c, r.ID).ExtractErr()
		})},
	})

	register(&Spec{
		Kind:    KindMember,
		Plural:  "members",
		Columns: []string{"NAME", "ID", "ADDRESS", "PORT", "WEIGHT", "BACKUP", "PROVISIONING", "OPERATING", "AGE"},
		// Members only exist below a pool, so there is no top-level list.
		Get: func(ctx context.Context, s *cloud.Session, ref Ref) (Resource, error) {
			c, err := s.LoadBalancer(ctx)
			if err != nil {
				return Resource{}, err
			}
			m, err := pools.GetMember(ctx, c, ref.ParentID, ref.ID).Extract()
			if err != nil {
				return Resource{}, err
			}
			return memberRes(*m, ref.ParentID), nil
		},
		Edges: []Edge{
			{Name: "Server", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				ps, err := memberPorts(ctx, s, r.Raw.(pools.Member))
				if err != nil {
					return nil, err
				}
				return devicesOf(ctx, s, ps, "")
			}},
			{Name: "Port", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				ps, err := memberPorts(ctx, s, r.Raw.(pools.Member))
				var out []Resource
				for _, p := range ps {
					out = append(out, portRes(p))
				}
				return out, err
			}},
			{Name: "Pool", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return fetch(ctx, s, KindPool, r.ParentID)
			}},
			{Name: "Subnet", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return fetch(ctx, s, KindSubnet, r.Raw.(pools.Member).SubnetID)
			}},
		},
		Actions: []Action{lbDelete(func(ctx context.Context, c *gophercloud.ServiceClient, r Resource) error {
			return pools.DeleteMember(ctx, c, r.ParentID, r.ID).ExtractErr()
		})},
	})

	register(&Spec{
		Kind:    KindHealthMonitor,
		Plural:  "healthmonitors",
		Aliases: []string{"hm", "hms", "monitor", "monitors", "healthmonitor"},
		Columns: []string{"NAME", "ID", "TYPE", "DELAY", "TIMEOUT", "RETRIES", "URL", "PROVISIONING", "OPERATING"},
		Scoped:  true,
		List: func(ctx context.Context, s *cloud.Session) ([]Resource, error) {
			c, err := s.LoadBalancer(ctx)
			if err != nil {
				return nil, err
			}
			pages, err := monitors.List(c, monitors.ListOpts{ProjectID: projectFilter(s)}).AllPages(ctx)
			if err != nil {
				return nil, err
			}
			all, err := monitors.ExtractMonitors(pages)
			if err != nil {
				return nil, err
			}
			out := make([]Resource, 0, len(all))
			for _, m := range all {
				out = append(out, monitorRes(m))
			}
			return out, nil
		},
		Get: func(ctx context.Context, s *cloud.Session, ref Ref) (Resource, error) {
			c, err := s.LoadBalancer(ctx)
			if err != nil {
				return Resource{}, err
			}
			m, err := monitors.Get(ctx, c, ref.ID).Extract()
			if err != nil {
				return Resource{}, err
			}
			return monitorRes(*m), nil
		},
		Edges: []Edge{
			{Name: "Pools", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				var ids []string
				for _, p := range r.Raw.(monitors.Monitor).Pools {
					ids = append(ids, p.ID)
				}
				return fetch(ctx, s, KindPool, ids...)
			}},
		},
		Actions: []Action{lbDelete(func(ctx context.Context, c *gophercloud.ServiceClient, r Resource) error {
			return monitors.Delete(ctx, c, r.ID).ExtractErr()
		})},
	})

	register(&Spec{
		Kind:    KindAmphora,
		Plural:  "amphorae",
		Aliases: []string{"amp", "amps", "amphora", "amphoras"},
		Columns: []string{"ID", "ROLE", "STATUS", "LOAD BALANCER", "LB NETWORK IP", "VRRP IP", "HA IP", "COMPUTE ID", "CERT EXPIRES", "AGE"},
		List: func(ctx context.Context, s *cloud.Session) ([]Resource, error) {
			return amphoraeWhere(ctx, s, amphorae.ListOpts{})
		},
		Get: func(ctx context.Context, s *cloud.Session, ref Ref) (Resource, error) {
			c, err := s.LoadBalancer(ctx)
			if err != nil {
				return Resource{}, err
			}
			a, err := amphorae.Get(ctx, c, ref.ID).Extract()
			if err != nil {
				return Resource{}, err
			}
			return amphoraRes(*a), nil
		},
		Edges: []Edge{
			{Name: "Instance", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return fetch(ctx, s, KindServer, r.Raw.(amphorae.Amphora).ComputeID)
			}},
			{Name: "Load balancer", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return fetch(ctx, s, KindLoadBalancer, r.Raw.(amphorae.Amphora).LoadbalancerID)
			}},
			{Name: "Ports", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				a := r.Raw.(amphorae.Amphora)
				if a.ComputeID == "" {
					return nil, nil
				}
				return portsWhere(ctx, s, ports.ListOpts{DeviceID: a.ComputeID})
			}},
			{Name: "VIP port", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return fetch(ctx, s, KindPort, r.Raw.(amphorae.Amphora).HAPortID)
			}},
			{Name: "Image", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return fetch(ctx, s, KindImage, r.Raw.(amphorae.Amphora).ImageID)
			}},
		},
		Actions: []Action{
			{ID: "failover", Key: 'f', Name: "Failover", Verb: "Failing over",
				Run: lbAction(func(ctx context.Context, c *gophercloud.ServiceClient, r Resource) error {
					return amphorae.Failover(ctx, c, r.ID).ExtractErr()
				})},
		},
	})
}

func lbAction(fn func(ctx context.Context, c *gophercloud.ServiceClient, r Resource) error) func(context.Context, *cloud.Session, Resource) error {
	return func(ctx context.Context, s *cloud.Session, r Resource) error {
		c, err := s.LoadBalancer(ctx)
		if err != nil {
			return err
		}
		return fn(ctx, c, r)
	}
}

func lbDelete(fn func(ctx context.Context, c *gophercloud.ServiceClient, r Resource) error) Action {
	return Action{ID: "delete", Key: 'd', Name: "Delete", Verb: "Deleting", Danger: true, Run: lbAction(fn)}
}

func loadBalancersWhere(ctx context.Context, s *cloud.Session, opts loadbalancers.ListOpts) ([]Resource, error) {
	c, err := s.LoadBalancer(ctx)
	if err != nil {
		return nil, err
	}
	pages, err := loadbalancers.List(c, opts).AllPages(ctx)
	if err != nil {
		return nil, err
	}
	all, err := loadbalancers.ExtractLoadBalancers(pages)
	if err != nil {
		return nil, err
	}
	out := make([]Resource, 0, len(all))
	for _, lb := range all {
		out = append(out, loadBalancerRes(lb))
	}
	return out, nil
}

func loadBalancerRes(lb loadbalancers.LoadBalancer) Resource {
	return Resource{
		Kind:      KindLoadBalancer,
		ID:        lb.ID,
		Name:      lb.Name,
		Status:    lbStatus(lb.ProvisioningStatus, lb.OperatingStatus),
		ProjectID: lb.ProjectID,
		Created:   lb.CreatedAt,
		Cells:     []string{lb.Name, lb.ID, lb.VipAddress, lb.ProvisioningStatus, lb.OperatingStatus, lb.Provider, lb.AvailabilityZone, Age(lb.CreatedAt)},
		Info:      fmt.Sprintf("%s/%s  %s", lb.ProvisioningStatus, lb.OperatingStatus, lb.VipAddress),
		Raw:       lb,
	}
}

func listenersWhere(ctx context.Context, s *cloud.Session, opts listeners.ListOpts) ([]Resource, error) {
	c, err := s.LoadBalancer(ctx)
	if err != nil {
		return nil, err
	}
	pages, err := listeners.List(c, opts).AllPages(ctx)
	if err != nil {
		return nil, err
	}
	all, err := listeners.ExtractListeners(pages)
	if err != nil {
		return nil, err
	}
	out := make([]Resource, 0, len(all))
	for _, l := range all {
		out = append(out, listenerRes(l))
	}
	return out, nil
}

func listenerRes(l listeners.Listener) Resource {
	lb := ""
	if len(l.Loadbalancers) > 0 {
		lb = l.Loadbalancers[0].ID
	}
	return Resource{
		Kind:      KindListener,
		ID:        l.ID,
		Name:      l.Name,
		Status:    lbStatus(l.ProvisioningStatus, l.OperatingStatus),
		ProjectID: l.ProjectID,
		Cells:     []string{l.Name, l.ID, l.Protocol, fmt.Sprint(l.ProtocolPort), lb, l.DefaultPoolID, l.ProvisioningStatus, l.OperatingStatus},
		Info:      fmt.Sprintf("%s:%d  %s/%s", l.Protocol, l.ProtocolPort, l.ProvisioningStatus, l.OperatingStatus),
		Raw:       l,
	}
}

func poolsWhere(ctx context.Context, s *cloud.Session, opts pools.ListOpts) ([]Resource, error) {
	c, err := s.LoadBalancer(ctx)
	if err != nil {
		return nil, err
	}
	pages, err := pools.List(c, opts).AllPages(ctx)
	if err != nil {
		return nil, err
	}
	all, err := pools.ExtractPools(pages)
	if err != nil {
		return nil, err
	}
	out := make([]Resource, 0, len(all))
	for _, p := range all {
		out = append(out, poolRes(p))
	}
	return out, nil
}

func poolRes(p pools.Pool) Resource {
	lb := ""
	if len(p.Loadbalancers) > 0 {
		lb = p.Loadbalancers[0].ID
	}
	return Resource{
		Kind:      KindPool,
		ID:        p.ID,
		Name:      p.Name,
		Status:    lbStatus(p.ProvisioningStatus, p.OperatingStatus),
		ProjectID: p.ProjectID,
		Cells:     []string{p.Name, p.ID, p.Protocol, p.LBMethod, fmt.Sprint(len(p.Members)), lb, p.ProvisioningStatus, p.OperatingStatus},
		Info:      fmt.Sprintf("%s %s  %d members  %s/%s", p.Protocol, p.LBMethod, len(p.Members), p.ProvisioningStatus, p.OperatingStatus),
		Raw:       p,
	}
}

func membersOf(ctx context.Context, c *gophercloud.ServiceClient, poolID string, opts pools.ListMembersOpts) ([]Resource, error) {
	pages, err := pools.ListMembers(c, poolID, opts).AllPages(ctx)
	if err != nil {
		return nil, err
	}
	all, err := pools.ExtractMembers(pages)
	if err != nil {
		return nil, err
	}
	out := make([]Resource, 0, len(all))
	for _, m := range all {
		out = append(out, memberRes(m, poolID))
	}
	return out, nil
}

func memberRes(m pools.Member, poolID string) Resource {
	name := m.Name
	if name == "" {
		name = fmt.Sprintf("%s:%d", m.Address, m.ProtocolPort)
	}
	return Resource{
		Kind:      KindMember,
		ID:        m.ID,
		Name:      name,
		Status:    lbStatus(m.ProvisioningStatus, m.OperatingStatus),
		ProjectID: m.ProjectID,
		ParentID:  poolID,
		Created:   m.CreatedAt,
		Cells: []string{name, m.ID, m.Address, fmt.Sprint(m.ProtocolPort), fmt.Sprint(m.Weight), yesNo(m.Backup),
			m.ProvisioningStatus, m.OperatingStatus, Age(m.CreatedAt)},
		Info: fmt.Sprintf("%s:%d  %s/%s", m.Address, m.ProtocolPort, m.ProvisioningStatus, m.OperatingStatus),
		Raw:  m,
	}
}

// memberPorts finds the Neutron port that owns a member's address.
func memberPorts(ctx context.Context, s *cloud.Session, m pools.Member) ([]portFull, error) {
	if m.Address == "" {
		return nil, nil
	}
	return portsRaw(ctx, s, ports.ListOpts{FixedIPs: []ports.FixedIPOpts{{IPAddress: m.Address, SubnetID: m.SubnetID}}})
}

func monitorRes(m monitors.Monitor) Resource {
	return Resource{
		Kind:      KindHealthMonitor,
		ID:        m.ID,
		Name:      m.Name,
		Status:    lbStatus(m.ProvisioningStatus, m.OperatingStatus),
		ProjectID: m.ProjectID,
		Cells: []string{m.Name, m.ID, m.Type, fmt.Sprintf("%ds", m.Delay), fmt.Sprintf("%ds", m.Timeout),
			fmt.Sprintf("%d/%d", m.MaxRetries, m.MaxRetriesDown), strings.TrimSpace(m.HTTPMethod + " " + m.URLPath), m.ProvisioningStatus, m.OperatingStatus},
		Info: fmt.Sprintf("%s every %ds", m.Type, m.Delay),
		Raw:  m,
	}
}

func amphoraeWhere(ctx context.Context, s *cloud.Session, opts amphorae.ListOptsBuilder) ([]Resource, error) {
	c, err := s.LoadBalancer(ctx)
	if err != nil {
		return nil, err
	}
	pages, err := amphorae.List(c, opts).AllPages(ctx)
	if err != nil {
		return nil, err
	}
	all, err := amphorae.ExtractAmphorae(pages)
	if err != nil {
		return nil, err
	}
	out := make([]Resource, 0, len(all))
	for _, a := range all {
		out = append(out, amphoraRes(a))
	}
	return out, nil
}

func amphoraRes(a amphorae.Amphora) Resource {
	expires := ""
	if !a.CertExpiration.IsZero() {
		expires = a.CertExpiration.Format("2006-01-02")
	}
	return Resource{
		Kind:    KindAmphora,
		ID:      a.ID,
		Status:  a.Status,
		Created: a.CreatedAt,
		Cells: []string{a.ID, a.Role, a.Status, a.LoadbalancerID, a.LBNetworkIP, a.VRRPIP, a.HAIP, a.ComputeID,
			expires, Age(a.CreatedAt)},
		Info: strings.TrimSpace(fmt.Sprintf("%s  %s  %s", a.Role, a.Status, a.LBNetworkIP)),
		Raw:  a,
	}
}
