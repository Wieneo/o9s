package resource

import (
	"context"
	"errors"
	"net"
	"regexp"
	"slices"
	"strings"

	"github.com/gophercloud/gophercloud/v2/openstack/loadbalancer/v2/loadbalancers"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/layer3/floatingips"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/layer3/routers"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/ports"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/subnets"

	"github.com/Wieneo/o9s/internal/cloud"
)

var (
	uuidRe = regexp.MustCompile(`^(?i)[0-9a-f]{8}-?[0-9a-f]{4}-?[0-9a-f]{4}-?[0-9a-f]{4}-?[0-9a-f]{12}$`)
	macRe  = regexp.MustCompile(`^(?i)([0-9a-f]{2}:){5}[0-9a-f]{2}$`)
)

// IsUUID reports whether s is an OpenStack style UUID.
func IsUUID(s string) bool { return uuidRe.MatchString(s) }

// LooksLikeID reports whether q is an IP address, UUID or MAC address, so
// that ":<q>" can be treated as a search.
func LooksLikeID(q string) bool {
	return net.ParseIP(q) != nil || uuidRe.MatchString(q) || macRe.MatchString(q)
}

// Find answers "what is this?" for an IP address, ID, MAC address or text.
// Each result's Note says why it matched.
func Find(ctx context.Context, s *cloud.Session, q string) ([]Resource, error) {
	return find(ctx, s, strings.TrimSpace(q))
}

func find(ctx context.Context, s *cloud.Session, q string) ([]Resource, error) {
	switch {
	case q == "":
		return nil, errors.New("nothing to search for")
	case net.ParseIP(q) != nil:
		return findIP(ctx, s, q)
	case uuidRe.MatchString(q):
		return findID(ctx, s, q)
	case macRe.MatchString(q):
		return noted("MAC address")(portsWhere(ctx, s, ports.ListOpts{MACAddress: strings.ToLower(q), ProjectID: projectFilter(s)}))
	}
	return findText(ctx, s, q)
}

// noted sets the match reason on results: noted("why")(list(...)).
func noted(note string) func([]Resource, error) ([]Resource, error) {
	return func(res []Resource, err error) ([]Resource, error) {
		for i := range res {
			res[i].Note = note
		}
		return res, err
	}
}

// quiet drops "forbidden" errors: searches touch admin-only APIs.
func quiet(res []Resource, err error) ([]Resource, error) {
	if IsForbidden(err) {
		return res, nil
	}
	return res, err
}

// gatherNoted runs searches concurrently and merges results found by more
// than one search, joining their notes.
func gatherNoted(ctx context.Context, fns ...func(context.Context) ([]Resource, error)) ([]Resource, error) {
	results := make([][]Resource, len(fns))
	wrapped := make([]func(context.Context) ([]Resource, error), len(fns))
	for i, fn := range fns {
		wrapped[i] = func(ctx context.Context) ([]Resource, error) {
			r, err := fn(ctx)
			results[i] = r
			return nil, err
		}
	}
	_, err := gather(ctx, wrapped...)
	var out []Resource
	index := map[Ref]int{}
	for _, rs := range results {
		for _, r := range rs {
			if i, ok := index[r.Ref()]; ok {
				if !strings.Contains(out[i].Note, r.Note) {
					out[i].Note += "; " + r.Note
				}
				continue
			}
			index[r.Ref()] = len(out)
			out = append(out, r)
		}
	}
	return out, err
}

func findIP(ctx context.Context, s *cloud.Session, ip string) ([]Resource, error) {
	parsed := net.ParseIP(ip)
	return gatherNoted(ctx,
		func(ctx context.Context) ([]Resource, error) {
			// The port and whatever is plugged into it (server, router, LB…).
			ps, err := portsRaw(ctx, s, ports.ListOpts{FixedIPs: []ports.FixedIPOpts{{IPAddress: ip}}, ProjectID: projectFilter(s)})
			if err != nil {
				return nil, err
			}
			var out []Resource
			for _, p := range ps {
				r := portRes(p)
				r.Note = "fixed IP of port"
				out = append(out, r)
				if p.DeviceOwner == "Octavia" || p.DeviceOwner == "network:router_gateway" {
					continue // covered by the VIP / gateway searches below
				}
				if dev, err := portDevice(ctx, s, p.Port); err == nil {
					for _, d := range dev {
						d.Note = "has this IP (" + p.DeviceOwner + ")"
						out = append(out, d)
					}
				}
			}
			return out, nil
		},
		func(ctx context.Context) ([]Resource, error) {
			return noted("floating IP")(floatingIPsWhere(ctx, s, floatingips.ListOpts{FloatingIP: ip, ProjectID: projectFilter(s)}))
		},
		func(ctx context.Context) ([]Resource, error) {
			return noted("fixed IP behind floating IP")(floatingIPsWhere(ctx, s, floatingips.ListOpts{FixedIP: ip, ProjectID: projectFilter(s)}))
		},
		func(ctx context.Context) ([]Resource, error) {
			return noted("VIP address")(loadBalancersWhere(ctx, s, loadbalancers.ListOpts{VipAddress: ip, ProjectID: projectFilter(s)}))
		},
		func(ctx context.Context) ([]Resource, error) {
			var fns []func(context.Context) ([]Resource, error)
			for field, note := range map[string]string{"lb_network_ip": "amphora management IP", "vrrp_ip": "amphora VRRP IP", "ha_ip": "amphora VIP"} {
				fns = append(fns, func(ctx context.Context) ([]Resource, error) {
					return quiet(noted(note)(amphoraeWhere(ctx, s, amphoraQuery{field: ip})))
				})
			}
			return gather(ctx, fns...)
		},
		func(ctx context.Context) ([]Resource, error) {
			all, err := routersWhere(ctx, s, routers.ListOpts{})
			var out []Resource
			for _, r := range all {
				for _, fip := range r.Raw.(routers.Router).GatewayInfo.ExternalFixedIPs {
					if fip.IPAddress == ip {
						r.Note = "router gateway IP"
						out = append(out, r)
					}
				}
			}
			return out, err
		},
		func(ctx context.Context) ([]Resource, error) {
			c, err := s.Network(ctx)
			if err != nil {
				return nil, err
			}
			pages, err := subnets.List(c, subnets.ListOpts{ProjectID: projectFilter(s)}).AllPages(ctx)
			if err != nil {
				return nil, err
			}
			all, err := subnets.ExtractSubnets(pages)
			var out []Resource
			for _, sn := range all {
				if _, cidr, e := net.ParseCIDR(sn.CIDR); e == nil && cidr.Contains(parsed) {
					r := subnetRes(sn, nil)
					r.Note = "subnet containing the address"
					out = append(out, r)
				}
			}
			return out, err
		},
	)
}

func findID(ctx context.Context, s *cloud.Session, id string) ([]Resource, error) {
	var fns []func(context.Context) ([]Resource, error)
	for _, sp := range All() {
		if sp.Get == nil || sp.Kind == KindMember || sp.Kind == KindCloud || sp.Kind == KindCluster {
			continue
		}
		fns = append(fns, func(ctx context.Context) ([]Resource, error) {
			r, err := sp.Get(ctx, s, Ref{Kind: sp.Kind, ID: id})
			if err != nil {
				if IsNotFound(err) || IsForbidden(err) || isBadRequest(err) {
					return nil, nil
				}
				return nil, err
			}
			r.Note = "ID"
			return []Resource{r}, nil
		})
	}
	res, err := gather(ctx, fns...)
	// Ports referencing the ID as their device are often what people look for.
	if devs, e := portsWhere(ctx, s, ports.ListOpts{DeviceID: id}); e == nil && len(res) == 0 {
		res, _ = noted("port whose device is this ID")(devs, nil)
	}
	return res, err
}

func isBadRequest(err error) bool {
	return err != nil && strings.Contains(err.Error(), "400")
}

// findText searches names and table cells (and Kubernetes labels) of the
// common kinds in the current scope, like a global "/" filter.
func findText(ctx context.Context, s *cloud.Session, q string) ([]Resource, error) {
	needle := strings.ToLower(q)
	kinds := []Kind{KindServer, KindLoadBalancer, KindListener, KindPool, KindAmphora, KindNetwork, KindSubnet,
		KindPort, KindRouter, KindFloatingIP, KindSecGroup, KindVolume, KindSnapshot, KindImage, KindFlavor}
	var fns []func(context.Context) ([]Resource, error)
	for _, k := range kinds {
		fns = append(fns, func(ctx context.Context) ([]Resource, error) {
			all, err := quiet(listed(ctx, s, k))
			var out []Resource
			for _, r := range all {
				hay := strings.ToLower(strings.Join(append(slices.Clone(r.Cells), r.Name, K8sLabel(r)), " "))
				if strings.Contains(hay, needle) {
					r.Note = "text match"
					if strings.Contains(strings.ToLower(r.Name), needle) {
						r.Note = "name match"
					}
					out = append(out, r)
				}
			}
			return out, err
		})
	}
	return gather(ctx, fns...)
}
