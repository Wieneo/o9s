package resource

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/flavors"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	"github.com/gophercloud/gophercloud/v2/openstack/loadbalancer/v2/amphorae"
	"github.com/gophercloud/gophercloud/v2/openstack/loadbalancer/v2/pools"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/layer3/floatingips"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/ports"

	"github.com/Wieneo/o9s/internal/cloud"
)

func init() {
	register(&Spec{
		Kind:    KindServer,
		Plural:  "servers",
		Aliases: []string{"srv", "vm", "vms", "instance", "instances"},
		Columns: []string{"NAME", "ID", "STATUS", "POWER", "NETWORKS", "FLAVOR", "IMAGE", "AZ", "HOST", "AGE"},
		Scoped:  true,
		List:    listServers,
		Get: func(ctx context.Context, s *cloud.Session, ref Ref) (Resource, error) {
			c, err := s.Compute(ctx)
			if err != nil {
				return Resource{}, err
			}
			sv, err := servers.Get(ctx, c, ref.ID).Extract()
			if err != nil {
				return Resource{}, err
			}
			return serverRes(*sv), nil
		},
		Edges: []Edge{
			{Name: "Flavor", Resolve: serverFlavor},
			{Name: "Image", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return fetch(ctx, s, KindImage, serverImageID(r.Raw.(servers.Server)))
			}},
			{Name: "Ports", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return portsWhere(ctx, s, ports.ListOpts{DeviceID: r.ID})
			}},
			{Name: "Networks", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				ps, err := serverPorts(ctx, s, r.ID)
				var ids []string
				for _, p := range ps {
					ids = append(ids, p.NetworkID)
				}
				res, err2 := fetch(ctx, s, KindNetwork, ids...)
				return res, errors.Join(err, err2)
			}},
			{Name: "Floating IPs", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				ps, err := serverPorts(ctx, s, r.ID)
				if err != nil {
					return nil, err
				}
				var fns []func(context.Context) ([]Resource, error)
				for _, p := range ps {
					fns = append(fns, func(ctx context.Context) ([]Resource, error) {
						return floatingIPsWhere(ctx, s, floatingips.ListOpts{PortID: p.ID})
					})
				}
				return gather(ctx, fns...)
			}},
			{Name: "Volumes", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				var ids []string
				for _, v := range r.Raw.(servers.Server).AttachedVolumes {
					ids = append(ids, v.ID)
				}
				return fetch(ctx, s, KindVolume, ids...)
			}},
			{Name: "Security groups", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				ps, err := serverPorts(ctx, s, r.ID)
				var ids []string
				for _, p := range ps {
					ids = append(ids, p.SecurityGroups...)
				}
				res, err2 := fetch(ctx, s, KindSecGroup, ids...)
				return res, errors.Join(err, err2)
			}},
			{Name: "Amphora", Quiet: true, Resolve: serverAmphora},
			{Name: "LB pool members", Lazy: true, Resolve: serverPoolMembers},
		},
		Actions: []Action{
			{ID: "start", Key: 's', Name: "Start", Verb: "Starting",
				When: func(r Resource) bool { return r.Status == "SHUTOFF" },
				Run: computeAction(func(ctx context.Context, c *gophercloud.ServiceClient, id string) error {
					return servers.Start(ctx, c, id).ExtractErr()
				})},
			{ID: "stop", Key: 'S', Name: "Stop", Verb: "Stopping",
				When: func(r Resource) bool { return r.Status == "ACTIVE" },
				Run: computeAction(func(ctx context.Context, c *gophercloud.ServiceClient, id string) error {
					return servers.Stop(ctx, c, id).ExtractErr()
				})},
			{ID: "reboot", Key: 'r', Name: "Reboot (soft)", Verb: "Rebooting",
				When: func(r Resource) bool { return r.Status == "ACTIVE" },
				Run: computeAction(func(ctx context.Context, c *gophercloud.ServiceClient, id string) error {
					return servers.Reboot(ctx, c, id, servers.RebootOpts{Type: servers.SoftReboot}).ExtractErr()
				})},
			{ID: "reboot-hard", Key: 'R', Name: "Reboot (hard)", Verb: "Hard rebooting",
				When: func(r Resource) bool { return !r.Missing && r.Status != "DELETED" },
				Run: computeAction(func(ctx context.Context, c *gophercloud.ServiceClient, id string) error {
					return servers.Reboot(ctx, c, id, servers.RebootOpts{Type: servers.HardReboot}).ExtractErr()
				})},
			{ID: "delete", Key: 'd', Name: "Delete", Verb: "Deleting", Danger: true,
				Run: computeAction(func(ctx context.Context, c *gophercloud.ServiceClient, id string) error {
					return servers.Delete(ctx, c, id).ExtractErr()
				})},
		},
		Logs: func(ctx context.Context, s *cloud.Session, r Resource) (string, error) {
			c, err := s.Compute(ctx)
			if err != nil {
				return "", err
			}
			return servers.ShowConsoleOutput(ctx, c, r.ID, servers.ShowConsoleOutputOpts{Length: 2000}).Extract()
		},
	})

	register(&Spec{
		Kind:    KindFlavor,
		Plural:  "flavors",
		Aliases: []string{"flv"},
		Columns: []string{"NAME", "ID", "VCPUS", "RAM", "DISK", "EPHEMERAL", "SWAP", "PUBLIC"},
		List: func(ctx context.Context, s *cloud.Session) ([]Resource, error) {
			c, err := s.Compute(ctx)
			if err != nil {
				return nil, err
			}
			opts := flavors.ListOpts{}
			if s.IsAdmin() {
				opts.AccessType = flavors.AllAccess
			}
			pages, err := flavors.ListDetail(c, opts).AllPages(ctx)
			if err != nil {
				return nil, err
			}
			all, err := flavors.ExtractFlavors(pages)
			if err != nil {
				return nil, err
			}
			out := make([]Resource, 0, len(all))
			for _, f := range all {
				out = append(out, flavorRes(f))
			}
			return out, nil
		},
		Get: func(ctx context.Context, s *cloud.Session, ref Ref) (Resource, error) {
			c, err := s.Compute(ctx)
			if err != nil {
				return Resource{}, err
			}
			f, err := flavors.Get(ctx, c, ref.ID).Extract()
			if err != nil {
				return Resource{}, err
			}
			return flavorRes(*f), nil
		},
		Edges: []Edge{
			{Name: "Servers", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return serversWhere(ctx, s, servers.ListOpts{Flavor: r.ID, AllTenants: s.AllProjects()})
			}},
		},
		Actions: []Action{
			{ID: "delete", Key: 'd', Name: "Delete", Verb: "Deleting", Danger: true,
				Run: computeAction(func(ctx context.Context, c *gophercloud.ServiceClient, id string) error {
					return flavors.Delete(ctx, c, id).ExtractErr()
				})},
		},
	})
}

func computeAction(fn func(ctx context.Context, c *gophercloud.ServiceClient, id string) error) func(context.Context, *cloud.Session, Resource) error {
	return func(ctx context.Context, s *cloud.Session, r Resource) error {
		c, err := s.Compute(ctx)
		if err != nil {
			return err
		}
		return fn(ctx, c, r.ID)
	}
}

func listServers(ctx context.Context, s *cloud.Session) ([]Resource, error) {
	res, err := serversWhere(ctx, s, servers.ListOpts{AllTenants: s.AllProjects()})
	if err != nil {
		return nil, err
	}
	// Image names are a nice-to-have; never fail the list because of them.
	if names, err := imageNames(ctx, s); err == nil {
		col := slices.Index(SpecFor(KindServer).Columns, "IMAGE")
		for i := range res {
			res[i].Cells[col] = nameOr(names, res[i].Cells[col])
		}
	}
	return res, nil
}

func serversWhere(ctx context.Context, s *cloud.Session, opts servers.ListOpts) ([]Resource, error) {
	c, err := s.Compute(ctx)
	if err != nil {
		return nil, err
	}
	// A domain-scoped token (project switch fallback) would list every
	// project's servers; the project filter is a no-op for project-scoped
	// tokens.
	opts.TenantID = projectFilter(s)
	pages, err := servers.List(c, opts).AllPages(ctx)
	if err != nil {
		return nil, err
	}
	all, err := servers.ExtractServers(pages)
	if err != nil {
		return nil, err
	}
	out := make([]Resource, 0, len(all))
	for _, sv := range all {
		out = append(out, serverRes(sv))
	}
	return out, nil
}

func serverImageID(sv servers.Server) string {
	if id, ok := sv.Image["id"].(string); ok {
		return id
	}
	return ""
}

func serverFlavorName(sv servers.Server) string {
	if n, ok := sv.Flavor["original_name"].(string); ok {
		return n
	}
	if id, ok := sv.Flavor["id"].(string); ok {
		return id
	}
	return ""
}

// serverIPs returns all addresses, floating ones marked with "*".
func serverIPs(sv servers.Server, markFloating bool) []string {
	nets := make([]string, 0, len(sv.Addresses))
	for n := range sv.Addresses {
		nets = append(nets, n)
	}
	slices.Sort(nets)
	var ips []string
	for _, n := range nets {
		list, _ := sv.Addresses[n].([]any)
		for _, a := range list {
			m, _ := a.(map[string]any)
			ip, _ := m["addr"].(string)
			if ip == "" {
				continue
			}
			if markFloating && m["OS-EXT-IPS:type"] == "floating" {
				ip += "*"
			}
			ips = append(ips, ip)
		}
	}
	return ips
}

func serverRes(sv servers.Server) Resource {
	status := sv.Status
	statusCell := status
	if sv.TaskState != "" {
		statusCell = status + " (" + sv.TaskState + ")"
	}
	image := serverImageID(sv)
	if image == "" {
		image = "(volume)"
	}
	host := sv.HypervisorHostname
	if host == "" {
		host = sv.Host
	}
	power := sv.PowerState.String()
	ips := strings.Join(serverIPs(sv, true), ", ")
	return Resource{
		Kind:      KindServer,
		ID:        sv.ID,
		Name:      sv.Name,
		Status:    statusOrTask(status, sv.TaskState),
		ProjectID: sv.TenantID,
		Created:   sv.Created,
		Cells:     []string{sv.Name, sv.ID, statusCell, power, ips, serverFlavorName(sv), image, sv.AvailabilityZone, host, Age(sv.Created)},
		Info:      strings.TrimSpace(statusCell + "  " + ips),
		Raw:       sv,
	}
}

func statusOrTask(status, task string) string {
	if task != "" {
		return strings.ToUpper(task)
	}
	return status
}

// serverFlavor resolves the flavor. With microversion >= 2.47 servers only
// embed the flavor's name, so look it up by name and fall back to the
// embedded data when the flavor is gone or private.
func serverFlavor(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
	sv := r.Raw.(servers.Server)
	if id, ok := sv.Flavor["id"].(string); ok {
		return fetch(ctx, s, KindFlavor, id)
	}
	name := serverFlavorName(sv)
	if name == "" {
		return nil, nil
	}
	all, err := memo(ctx, s, "flavors", 5*time.Minute, func(ctx context.Context) ([]Resource, error) {
		return SpecFor(KindFlavor).List(ctx, s)
	})
	if err == nil {
		for _, f := range all {
			if f.Name == name {
				return []Resource{f}, nil
			}
		}
	}
	num := func(k string) string {
		if v, ok := sv.Flavor[k].(float64); ok {
			return fmt.Sprint(int(v))
		}
		return ""
	}
	return []Resource{{
		Kind:  KindFlavor,
		ID:    name,
		Name:  name,
		Info:  "embedded copy (flavor not visible)",
		Cells: []string{name, "", num("vcpus"), num("ram"), num("disk"), num("ephemeral"), num("swap"), ""},
		Raw:   sv.Flavor,
	}}, nil
}

// serverAmphora finds the Octavia amphora running on this instance. Octavia
// names amphora VMs "amphora-<amphora id>", which avoids a full scan.
func serverAmphora(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
	if !strings.HasPrefix(r.Name, "amphora-") {
		return nil, nil
	}
	c, err := s.LoadBalancer(ctx)
	if err != nil {
		return nil, err
	}
	a, err := amphorae.Get(ctx, c, strings.TrimPrefix(r.Name, "amphora-")).Extract()
	if err == nil && a.ComputeID == r.ID {
		return []Resource{amphoraRes(*a)}, nil
	}
	if err != nil && !IsNotFound(err) {
		return nil, err
	}
	pages, err := amphorae.List(c, amphoraQuery{"compute_id": r.ID}).AllPages(ctx)
	if err != nil {
		return nil, err
	}
	all, err := amphorae.ExtractAmphorae(pages)
	if err != nil {
		return nil, err
	}
	var out []Resource
	for _, a := range all {
		out = append(out, amphoraRes(a))
	}
	return out, nil
}

// serverPoolMembers finds Octavia pool members pointing at this server's IPs.
func serverPoolMembers(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
	return membersForIPs(ctx, s, r.ProjectID, serverIPs(r.Raw.(servers.Server), false))
}

// membersForIPs scans the pools of a project for members with these addresses.
func membersForIPs(ctx context.Context, s *cloud.Session, projectID string, ips []string) ([]Resource, error) {
	if len(ips) == 0 {
		return nil, nil
	}
	c, err := s.LoadBalancer(ctx)
	if err != nil {
		return nil, err
	}
	pages, err := pools.List(c, pools.ListOpts{ProjectID: projectID}).AllPages(ctx)
	if err != nil {
		return nil, err
	}
	all, err := pools.ExtractPools(pages)
	if err != nil {
		return nil, err
	}
	var fns []func(context.Context) ([]Resource, error)
	for _, p := range all {
		if len(p.Members) == 0 {
			continue
		}
		for _, ip := range ips {
			fns = append(fns, func(ctx context.Context) ([]Resource, error) {
				return membersOf(ctx, c, p.ID, pools.ListMembersOpts{Address: ip})
			})
		}
	}
	return gather(ctx, fns...)
}

func flavorRes(f flavors.Flavor) Resource {
	return Resource{
		Kind: KindFlavor,
		ID:   f.ID,
		Name: f.Name,
		Cells: []string{f.Name, f.ID, fmt.Sprint(f.VCPUs), bytesHuman(int64(f.RAM) << 20),
			fmt.Sprintf("%dG", f.Disk), fmt.Sprintf("%dG", f.Ephemeral), fmt.Sprintf("%dM", f.Swap), yesNo(f.IsPublic)},
		Info: fmt.Sprintf("%d vCPU  %s RAM  %dG disk", f.VCPUs, bytesHuman(int64(f.RAM)<<20), f.Disk),
		Raw:  f,
	}
}
