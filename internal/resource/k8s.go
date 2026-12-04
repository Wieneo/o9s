package resource

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/volumes"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	"github.com/gophercloud/gophercloud/v2/openstack/loadbalancer/v2/listeners"
	"github.com/gophercloud/gophercloud/v2/openstack/loadbalancer/v2/loadbalancers"
	"github.com/gophercloud/gophercloud/v2/openstack/loadbalancer/v2/monitors"
	"github.com/gophercloud/gophercloud/v2/openstack/loadbalancer/v2/pools"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/layer3/floatingips"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/layer3/routers"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/security/groups"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/subnets"

	"github.com/Wieneo/o9s/internal/cloud"
)

// K8s describes which Kubernetes cluster an OpenStack resource belongs to,
// derived from the conventions of Gardener (machine-controller-manager),
// kOps, the OpenStack cloud controller manager (OCCM) and the Cinder CSI
// driver.
type K8s struct {
	Cluster   string // e.g. shoot--demo--testing or prod.k8s.local
	Distro    string // Gardener, kOps or "" (unknown)
	Role      string // node, control plane, bastion, node disk, etcd, service, pvc, infra
	Namespace string
	Name      string
	Pool      string // worker pool / instance group of a node
}

// kOps conventions (k8s.io/kops upup/pkg/fi/cloudup/openstack): servers carry
// these metadata keys, ports and other Neutron resources a
// "KubernetesCluster=<name>" tag.
const (
	kopsCluster       = "KubernetesCluster"
	kopsClusterShort  = "k8s"
	kopsRole          = "KopsRole"
	kopsInstanceGroup = "KopsInstanceGroup"
	kopsEtcdPrefix    = "k8s.io/etcd/"
	// The generic in-cluster name CCM and the Cinder CSI driver use in their
	// names, descriptions and volume metadata. It is not the OpenStack
	// cluster name nodes carry (e.g. "prod.k8s.local"), so claims using it
	// carry no cluster information.
	k8sInternalCluster = "kubernetes"
)

// tagValue returns the value of a "key=value" Neutron tag.
func tagValue(tags []string, key string) string {
	for _, t := range tags {
		if v, ok := strings.CutPrefix(t, key+"="); ok {
			return v
		}
	}
	return ""
}

func kopsRoleName(role string) string {
	switch strings.ToLower(role) {
	case "master", "controlplane", "control-plane":
		return "control plane"
	case "bastion":
		return "bastion"
	case "apiserver":
		return "api server"
	}
	return "node"
}

// distro guesses the kind of cluster from its name.
func distro(cluster string) string {
	if strings.HasPrefix(cluster, "shoot--") {
		return "Gardener"
	}
	return ""
}

const clusterMetaPrefix = "kubernetes.io-cluster-"

var shootName = regexp.MustCompile(`^shoot--[a-z0-9]([a-z0-9-]*[a-z0-9])?--[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

// ShortCluster renders "shoot--demo--testing" as "demo/testing".
func ShortCluster(c string) string {
	if rest, ok := strings.CutPrefix(c, "shoot--"); ok {
		if project, shoot, ok := strings.Cut(rest, "--"); ok {
			return project + "/" + shoot
		}
	}
	return c
}

// Label is a compact description, e.g. "demo/testing svc default/nginx".
func (k K8s) Label() string {
	if k.Cluster == "" {
		return ""
	}
	out := ShortCluster(k.Cluster)
	switch k.Role {
	case "service":
		out += " svc " + k.Namespace + "/" + k.Name
	case "pvc":
		out += " pvc " + k.Namespace + "/" + k.Name
	case "node", "control plane", "bastion":
		out += " " + k.Role
		if k.Pool != "" {
			out += " (" + k.Pool + ")"
		}
	case "":
	default:
		out += " " + k.Role
	}
	return out
}

func clusterFromMeta(meta map[string]string) string {
	for k := range meta {
		if c, ok := strings.CutPrefix(k, clusterMetaPrefix); ok && c != "" {
			return c
		}
	}
	return ""
}

func clusterFromTags(tags []string) string {
	for _, t := range tags {
		if c, ok := strings.CutPrefix(t, clusterMetaPrefix); ok && c != "" {
			return c
		}
	}
	return ""
}

// parseKubeService parses OCCM names such as
// "kube_service_<cluster>_<namespace>_<service>" and the
// "listener_0_kube_service_…"/"pool_0_kube_service_…" variants.
func parseKubeService(name string) (K8s, bool) {
	i := strings.Index(name, "kube_service_")
	if i < 0 {
		return K8s{}, false
	}
	parts := strings.Split(name[i+len("kube_service_"):], "_")
	if len(parts) < 3 {
		return K8s{}, false
	}
	n := len(parts)
	k := K8s{Cluster: strings.Join(parts[:n-2], "_"), Role: "service", Namespace: parts[n-2], Name: parts[n-1]}
	return serviceClaim(k)
}

// serviceClaim drops CCM claims that use the generic in-cluster name, which
// is not an OpenStack cluster name.
func serviceClaim(k K8s) (K8s, bool) {
	if k.Cluster == k8sInternalCluster {
		return K8s{}, false
	}
	return k, true
}

// parseServiceDescription parses OCCM descriptions such as
// "Kubernetes external service default/nginx from cluster shoot--demo--x".
func parseServiceDescription(desc string) (K8s, bool) {
	_, rest, ok := strings.Cut(desc, "Kubernetes external service ")
	if !ok {
		return K8s{}, false
	}
	svc, cluster, ok := strings.Cut(rest, " from cluster ")
	if !ok {
		return K8s{}, false
	}
	ns, name, _ := strings.Cut(svc, "/")
	return serviceClaim(K8s{Cluster: strings.TrimSpace(cluster), Role: "service", Namespace: ns, Name: name})
}

// K8sOf reports the Kubernetes cluster a resource belongs to, if any.
func K8sOf(r Resource) (K8s, bool) {
	switch raw := r.Raw.(type) {
	case servers.Server:
		if c := clusterFromMeta(raw.Metadata); c != "" {
			pool := raw.Metadata["worker.gardener.cloud-pool"]
			if pool == "" {
				pool = raw.Metadata["worker.garden.sapcloud.io-group"]
			}
			return K8s{Cluster: c, Distro: distro(c), Role: "node", Pool: pool}, true
		}
		c := raw.Metadata[kopsCluster]
		if c == "" {
			c = raw.Metadata[kopsClusterShort] // bastions only carry this one
		}
		if c != "" && (raw.Metadata[kopsInstanceGroup] != "" || raw.Metadata[kopsRole] != "") {
			return K8s{Cluster: c, Distro: "kOps", Role: kopsRoleName(raw.Metadata[kopsRole]), Pool: raw.Metadata[kopsInstanceGroup]}, true
		}
	case volumes.Volume:
		if c := raw.Metadata["cinder.csi.openstack.org/cluster"]; c != "" {
			// A generic name is the driver's own in-cluster name, not an
			// OpenStack cluster name: keep the PVC identity, the cluster is
			// resolved from the attached node (clusterOf).
			if c == k8sInternalCluster {
				c = ""
			}
			return K8s{Cluster: c, Distro: distro(c), Role: "pvc", Namespace: raw.Metadata["csi.storage.k8s.io/pvc/namespace"], Name: raw.Metadata["csi.storage.k8s.io/pvc/name"]}, true
		}
		if c := clusterFromMeta(raw.Metadata); c != "" {
			return K8s{Cluster: c, Distro: distro(c), Role: "node disk"}, true
		}
		if c := raw.Metadata[kopsCluster]; c != "" {
			role := "volume"
			for k := range raw.Metadata {
				if strings.HasPrefix(k, kopsEtcdPrefix) {
					role = "etcd"
				}
			}
			return K8s{Cluster: c, Distro: "kOps", Role: role}, true
		}
	case portFull:
		if c := clusterFromTags(raw.Tags); c != "" {
			return K8s{Cluster: c, Distro: distro(c), Role: "node port"}, true
		}
		if c := tagValue(raw.Tags, kopsCluster); c != "" {
			return K8s{Cluster: c, Distro: "kOps", Role: "node port", Pool: tagValue(raw.Tags, kopsInstanceGroup)}, true
		}
	case loadbalancers.LoadBalancer:
		if k, ok := parseKubeService(raw.Name); ok {
			return k, true
		}
		return parseServiceDescription(raw.Description)
	case listeners.Listener:
		return parseKubeService(raw.Name)
	case pools.Pool:
		return parseKubeService(raw.Name)
	case monitors.Monitor:
		return parseKubeService(raw.Name)
	case floatingips.FloatingIP:
		return parseServiceDescription(raw.Description)
	case networkFull:
		return infraOf(r.Name, raw.Tags)
	case subnets.Subnet:
		return infraOf(r.Name, raw.Tags)
	case routers.Router:
		return infraOf(r.Name, raw.Tags)
	case groups.SecGroup:
		return infraOf(r.Name, raw.Tags)
	}
	return K8s{}, false
}

// infraOf detects cluster infrastructure: Gardener names networks, routers
// and security groups after the shoot; kOps tags them.
func infraOf(name string, tags []string) (K8s, bool) {
	if shootName.MatchString(name) {
		return K8s{Cluster: name, Distro: "Gardener", Role: "infra"}, true
	}
	if c := tagValue(tags, kopsCluster); c != "" {
		return K8s{Cluster: c, Distro: "kOps", Role: "infra"}, true
	}
	return K8s{}, false
}

// clusterOf reports the cluster a resource is attributed to, given the
// cluster of each server in scope. Volumes follow the cluster of the server
// they are attached to: their CSI cluster metadata is the driver's own
// in-cluster name, not the OpenStack cluster name the nodes carry. A claim
// without a cluster name is not a claim.
func clusterOf(r Resource, srvCluster map[string]string) (K8s, bool) {
	k, ok := K8sOf(r)
	if ok {
		if v, is := r.Raw.(volumes.Volume); is {
			for _, a := range v.Attachments {
				if c := srvCluster[a.ServerID]; c != "" {
					k.Cluster = c
				}
			}
		}
		if k.Cluster == "" {
			return K8s{}, false
		}
	}
	return k, ok
}

// K8sLabel is K8sOf(r).Label() or "".
func K8sLabel(r Resource) string {
	k, _ := K8sOf(r)
	return k.Label()
}

// --- clusters as a resource kind ------------------------------------------------------

// clusterMembers are the kinds scanned to discover clusters.
var clusterMembers = []struct {
	edge string
	kind Kind
}{
	{"Nodes", KindServer},
	{"Load balancers", KindLoadBalancer},
	{"Floating IPs", KindFloatingIP},
	{"Volumes", KindVolume},
	{"Networks", KindNetwork},
	{"Routers", KindRouter},
	{"Security groups", KindSecGroup},
}

type clusterInfo struct {
	Name     string         `json:"name"`
	Distro   string         `json:"type,omitempty"`
	Status   string         `json:"status"`
	Counts   map[string]int `json:"resources"`
	Nodes    int            `json:"-"`
	Infra    bool           `json:"-"`
	Services []string       `json:"services,omitempty"`
}

func scanClusters(ctx context.Context, s *cloud.Session) (map[string]*clusterInfo, map[Kind][]Resource, error) {
	lists := make([][]Resource, len(clusterMembers))
	fns := make([]func(context.Context) ([]Resource, error), len(clusterMembers))
	for i, m := range clusterMembers {
		fns[i] = func(ctx context.Context) ([]Resource, error) {
			res, err := listed(ctx, s, m.kind)
			if IsForbidden(err) {
				err = nil
			}
			lists[i] = res
			return nil, err
		}
	}
	_, err := gather(ctx, fns...)
	byKind := map[Kind][]Resource{}
	for i, m := range clusterMembers {
		byKind[m.kind] = lists[i]
	}
	srvCluster := map[string]string{} // server ID → cluster, for volume attribution
	for _, r := range byKind[KindServer] {
		if k, ok := K8sOf(r); ok {
			srvCluster[r.ID] = k.Cluster
		}
	}
	clusters := map[string]*clusterInfo{}
	for _, m := range clusterMembers {
		for _, r := range byKind[m.kind] {
			k, ok := clusterOf(r, srvCluster)
			if !ok {
				continue
			}
			c := clusters[k.Cluster]
			if c == nil {
				c = &clusterInfo{Name: k.Cluster, Counts: map[string]int{}}
				clusters[k.Cluster] = c
			}
			if c.Distro == "" {
				c.Distro = k.Distro
			}
			c.Counts[m.edge]++
			switch {
			case m.kind == KindServer:
				c.Nodes++
			case m.kind == KindNetwork || m.kind == KindRouter:
				c.Infra = true
			case k.Role == "service":
				if svc := k.Namespace + "/" + k.Name; !slices.Contains(c.Services, svc) {
					c.Services = append(c.Services, svc)
				}
			}
		}
	}
	for _, c := range clusters {
		switch {
		case c.Nodes > 0:
			c.Status = "ACTIVE"
		case c.Infra:
			c.Status = "NO NODES"
		default:
			c.Status = "ORPHANED"
		}
	}
	return clusters, byKind, err
}

func clusterRes(c *clusterInfo) Resource {
	n := func(k string) string { return fmt.Sprint(c.Counts[k]) }
	info := map[string]string{
		"ACTIVE":   fmt.Sprintf("%d nodes", c.Nodes),
		"NO NODES": "no nodes – hibernated or being deleted?",
		"ORPHANED": "no nodes and no network here – leftovers of a deleted cluster?",
	}[c.Status]
	return Resource{
		Kind:   KindCluster,
		ID:     c.Name,
		Name:   c.Name,
		Status: c.Status,
		Cells: []string{c.Name, c.Distro, c.Status, n("Nodes"), n("Load balancers"), n("Floating IPs"), n("Volumes"),
			yesNo(c.Infra), strings.Join(c.Services, ", ")},
		Info: info,
		Raw:  *c,
	}
}

func init() {
	sp := &Spec{
		Kind:    KindCluster,
		Plural:  "clusters",
		Aliases: []string{"cluster", "k8s", "shoots", "shoot", "gardener"},
		Columns: []string{"NAME", "TYPE", "STATUS", "NODES", "LBS", "FIPS", "VOLUMES", "NETWORK", "SERVICES"},
		Scoped:  true,
		List: func(ctx context.Context, s *cloud.Session) ([]Resource, error) {
			clusters, _, err := scanClusters(ctx, s)
			var out []Resource
			for _, c := range clusters {
				out = append(out, clusterRes(c))
			}
			return out, err
		},
		Get: func(ctx context.Context, s *cloud.Session, ref Ref) (Resource, error) {
			clusters, _, err := scanClusters(ctx, s)
			if c := clusters[ref.ID]; c != nil {
				return clusterRes(c), nil
			}
			if err == nil {
				err = fmt.Errorf("cluster %s: %w", ref.ID, errNotFound)
			}
			return Resource{}, err
		},
	}
	for _, m := range clusterMembers {
		sp.Edges = append(sp.Edges, Edge{Name: m.edge, Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
			all, err := listed(ctx, s, m.kind)
			return slices.DeleteFunc(all, func(x Resource) bool {
				k, ok := K8sOf(x)
				return !ok || k.Cluster != r.ID
			}), err
		}})
	}
	register(sp)
}
