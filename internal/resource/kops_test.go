package resource

import (
	"testing"

	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/volumes"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/security/groups"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/networks"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/ports"
)

// Shapes follow kOps' OpenStack model (pkg/model/openstackmodel,
// upup/pkg/fi/cloudup/openstack).
func TestKOpsDetection(t *testing.T) {
	const cluster = "prod.k8s.local"
	cases := []struct {
		name string
		res  Resource
		want K8s
	}{
		{"control plane", Resource{Kind: KindServer, Raw: servers.Server{Metadata: map[string]string{
			"KubernetesCluster": cluster, "k8s": cluster, "KopsRole": "ControlPlane",
			"KopsInstanceGroup": "control-plane-nova-1", "KopsNetwork": cluster}}},
			K8s{Cluster: cluster, Distro: "kOps", Role: "control plane", Pool: "control-plane-nova-1"}},
		{"node", Resource{Kind: KindServer, Raw: servers.Server{Metadata: map[string]string{
			"KubernetesCluster": cluster, "k8s": cluster, "KopsRole": "Node", "KopsInstanceGroup": "nodes-nova"}}},
			K8s{Cluster: cluster, Distro: "kOps", Role: "node", Pool: "nodes-nova"}},
		{"bastion (only the short key)", Resource{Kind: KindServer, Raw: servers.Server{Metadata: map[string]string{
			"k8s": cluster, "KopsRole": "Bastion", "KopsInstanceGroup": "bastions"}}},
			K8s{Cluster: cluster, Distro: "kOps", Role: "bastion", Pool: "bastions"}},
		{"etcd volume", Resource{Kind: KindVolume, Raw: volumes.Volume{Metadata: map[string]string{
			"KubernetesCluster": cluster, "k8s.io/etcd/main": "a/a", "k8s.io/role/control-plane": "1"}}},
			K8s{Cluster: cluster, Distro: "kOps", Role: "etcd"}},
		{"port", Resource{Kind: KindPort, Raw: portFull{Port: ports.Port{Tags: []string{
			"KopsInstanceGroup=nodes-nova", "KopsName=port-nodes-nova-1", "KubernetesCluster=" + cluster}}}},
			K8s{Cluster: cluster, Distro: "kOps", Role: "node port", Pool: "nodes-nova"}},
		{"network", Resource{Kind: KindNetwork, Name: cluster, Raw: networkFull{Network: networks.Network{Tags: []string{"KubernetesCluster=" + cluster}}}},
			K8s{Cluster: cluster, Distro: "kOps", Role: "infra"}},
		{"security group", Resource{Kind: KindSecGroup, Name: "nodes." + cluster, Raw: groups.SecGroup{Tags: []string{"KubernetesCluster=" + cluster}}},
			K8s{Cluster: cluster, Distro: "kOps", Role: "infra"}},
		{"plain server", Resource{Kind: KindServer, Raw: servers.Server{Metadata: map[string]string{"k8s": "not-kops"}}}, K8s{}},
	}
	for _, c := range cases {
		got, _ := K8sOf(c.res)
		if got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
	if l := K8sLabel(cases[0].res); l != "prod.k8s.local control plane (control-plane-nova-1)" {
		t.Errorf("label = %q", l)
	}
	// Gardener resources say so too.
	g, _ := K8sOf(Resource{Kind: KindServer, Raw: servers.Server{Metadata: map[string]string{"kubernetes.io-cluster-shoot--p--s": "1"}}})
	if g.Distro != "Gardener" || g.Cluster != "shoot--p--s" {
		t.Errorf("gardener: %+v", g)
	}
}
