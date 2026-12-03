package resource

import (
	"context"
	"fmt"

	"github.com/gophercloud/gophercloud/v2/openstack/loadbalancer/v2/loadbalancers"

	"github.com/Wieneo/o9s/internal/cloud"
)

// StatusNode is one entry of Octavia's load balancer status tree.
type StatusNode struct {
	Kind     Kind
	ID       string
	Name     string
	Prov     string
	Oper     string
	Detail   string // member address:port, monitor type
	ParentID string // pool of a member
	Children []StatusNode
}

// Status is the combined status used for colouring.
func (n StatusNode) Status() string { return lbStatus(n.Prov, n.Oper) }

// Ref identifies the underlying resource.
func (n StatusNode) Ref() Ref { return Ref{Kind: n.Kind, ID: n.ID, ParentID: n.ParentID} }

// Problems counts nodes (including n) that are not ACTIVE/ONLINE.
func (n StatusNode) Problems() int {
	c := 0
	if (n.Prov != "" && n.Prov != "ACTIVE") || (n.Oper != "" && n.Oper != "ONLINE" && n.Oper != "NO_MONITOR") {
		c++
	}
	for _, ch := range n.Children {
		c += ch.Problems()
	}
	return c
}

// gophercloud's StatusTree reuses the pool struct, whose monitor is tagged
// "healthmonitor"; the status API calls it "health_monitor".
type statusDoc struct {
	Statuses struct {
		LB struct {
			statusCommon
			Listeners []struct {
				statusCommon
				Pools []struct {
					statusCommon
					Monitor *struct {
						statusCommon
						Type string `json:"type"`
					} `json:"health_monitor"`
					Members []struct {
						statusCommon
						Address string `json:"address"`
						Port    int    `json:"protocol_port"`
					} `json:"members"`
				} `json:"pools"`
			} `json:"listeners"`
		} `json:"loadbalancer"`
	} `json:"statuses"`
}

type statusCommon struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Prov string `json:"provisioning_status"`
	Oper string `json:"operating_status"`
}

func (c statusCommon) node(kind Kind) StatusNode {
	return StatusNode{Kind: kind, ID: c.ID, Name: c.Name, Prov: c.Prov, Oper: c.Oper}
}

// LoadBalancerStatus fetches the full operational status tree of a load
// balancer in one call: listeners → pools → health monitor and members.
func LoadBalancerStatus(ctx context.Context, s *cloud.Session, id string) (StatusNode, error) {
	c, err := s.LoadBalancer(ctx)
	if err != nil {
		return StatusNode{}, err
	}
	var doc statusDoc
	if err := loadbalancers.GetStatuses(ctx, c, id).ExtractInto(&doc); err != nil {
		return StatusNode{}, err
	}
	lb := doc.Statuses.LB
	root := lb.node(KindLoadBalancer)
	if root.ID == "" {
		root.ID = id
	}
	for _, l := range lb.Listeners {
		ln := l.node(KindListener)
		for _, p := range l.Pools {
			pn := p.node(KindPool)
			if p.Monitor != nil {
				mn := p.Monitor.node(KindHealthMonitor)
				mn.Detail = p.Monitor.Type
				pn.Children = append(pn.Children, mn)
			}
			for _, m := range p.Members {
				mn := m.node(KindMember)
				mn.Detail = fmt.Sprintf("%s:%d", m.Address, m.Port)
				mn.ParentID = p.ID
				pn.Children = append(pn.Children, mn)
			}
			ln.Children = append(ln.Children, pn)
		}
		root.Children = append(root.Children, ln)
	}
	return root, nil
}
