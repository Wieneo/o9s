package resource

import (
	"testing"

	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/volumes"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	"github.com/gophercloud/gophercloud/v2/openstack/loadbalancer/v2/loadbalancers"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/layer3/floatingips"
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
		// CCM and CSI use the generic in-cluster name "kubernetes", which is
		// not an OpenStack cluster name: the PVC keeps its identity, the
		// cluster is resolved from the attached node (clusterOf).
		{"pvc with generic CSI cluster", Resource{Kind: KindVolume, Raw: volumes.Volume{Metadata: map[string]string{
			"cinder.csi.openstack.org/cluster": "kubernetes", "csi.storage.k8s.io/pvc/namespace": "gitea", "csi.storage.k8s.io/pvc/name": "db"}}},
			K8s{Role: "pvc", Namespace: "gitea", Name: "db"}},
		{"FIP with generic CCM cluster", Resource{Kind: KindFloatingIP, Raw: floatingips.FloatingIP{
			Description: "Floating IP for Kubernetes external service ingress-nginx/ingress-nginx-controller from cluster kubernetes"}}, K8s{}},
		{"LB with generic CCM cluster", Resource{Kind: KindLoadBalancer, Raw: loadbalancers.LoadBalancer{
			Name: "kube_service_kubernetes_default_nginx"}}, K8s{}},
		{"FIP with real cluster", Resource{Kind: KindFloatingIP, Raw: floatingips.FloatingIP{
			Description: "Floating IP for Kubernetes external service default/old-app from cluster " + cluster}},
			K8s{Cluster: cluster, Role: "service", Namespace: "default", Name: "old-app"}},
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

func TestKOpsVolumeAttribution(t *testing.T) {
	const cluster = "prod.k8s.local"
	node := Resource{Kind: KindServer, ID: "node-1", Raw: servers.Server{Metadata: map[string]string{
		"KubernetesCluster": cluster, "KopsRole": "Node", "KopsInstanceGroup": "nodes-nova"}}}
	srvCluster := map[string]string{}
	if k, ok := K8sOf(node); ok {
		srvCluster[node.ID] = k.Cluster
	}
	// A pvc whose CSI cluster is the generic name follows its node.
	pvc := Resource{Kind: KindVolume, Raw: volumes.Volume{
		Metadata: map[string]string{"cinder.csi.openstack.org/cluster": "kubernetes",
			"csi.storage.k8s.io/pvc/namespace": "gitea", "csi.storage.k8s.io/pvc/name": "db"},
		Attachments: []volumes.Attachment{{ServerID: "node-1"}}},
	}
	if k, ok := clusterOf(pvc, srvCluster); !ok || k != (K8s{Cluster: cluster, Role: "pvc", Namespace: "gitea", Name: "db"}) {
		t.Errorf("attached pvc: %+v, %v", k, ok)
	}
	// Unattached, it has no cluster.
	detached := Resource{Kind: KindVolume, Raw: volumes.Volume{
		Metadata: map[string]string{"cinder.csi.openstack.org/cluster": "kubernetes"}}}
	if _, ok := clusterOf(detached, srvCluster); ok {
		t.Error("unattached pvc with generic CSI cluster: got a cluster")
	}
	// A pvc claiming a real cluster keeps it.
	real := Resource{Kind: KindVolume, Raw: volumes.Volume{
		Metadata: map[string]string{"cinder.csi.openstack.org/cluster": "shoot--p--s"}}}
	if k, ok := clusterOf(real, srvCluster); !ok || k.Cluster != "shoot--p--s" || k.Distro != "Gardener" {
		t.Errorf("real-cluster pvc: %+v, %v", k, ok)
	}
}
