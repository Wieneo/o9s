// Package fakecloud is an in-memory OpenStack API (Keystone, Nova, Neutron,
// Octavia, Cinder, Glance) with a small but realistic topology. It backs the
// tests and `o9s --demo`, so actions can be tried without a real cloud.
package fakecloud

import (
	"cmp"
	"context"
	"crypto/sha1"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gophercloud/gophercloud/v2"

	"github.com/Wieneo/o9s/internal/cloud"
)

// Options configure the fake cloud.
type Options struct {
	// Admin grants the admin role: amphorae, all_tenants and other
	// projects' resources become visible.
	Admin bool
}

// Call is a recorded mutating request.
type Call struct {
	Method string
	Path   string
	Body   string
}

// Cloud is a running fake OpenStack.
type Cloud struct {
	srv  *httptest.Server
	opts Options

	mu           sync.Mutex
	data         map[string][]map[string]any
	calls        []Call
	lists        map[string]int // list requests per collection
	fails        []failure      // injected API errors (Fail)
	console      map[string]int // console requests per server
	token        string         // project ID of the most recent token
	domainScoped bool           // the most recent token is scoped to the domain
}

// ID derives a stable UUID from a fixture name, e.g. ID("server/web-1").
func ID(name string) string {
	h := sha1.Sum([]byte(name))
	return fmt.Sprintf("%x-%x-%x-%x-%x", h[0:4], h[4:6], h[6:8], h[8:10], h[10:16])
}

// Project IDs.
var (
	ProjectDemo    = strings.ReplaceAll(ID("project/demo"), "-", "")
	ProjectService = strings.ReplaceAll(ID("project/service"), "-", "")
)

// New starts the fake cloud.
func New(opts Options) *Cloud {
	c := &Cloud{opts: opts, data: fixtures(), token: ProjectDemo}
	c.srv = httptest.NewServer(http.HandlerFunc(c.serve))
	return c
}

func (c *Cloud) Close()      { c.srv.Close() }
func (c *Cloud) URL() string { return c.srv.URL }

// AuthOptions for the demo user.
func (c *Cloud) AuthOptions() gophercloud.AuthOptions {
	return gophercloud.AuthOptions{
		IdentityEndpoint: c.srv.URL + "/identity/v3",
		Username:         "demo",
		Password:         "demo",
		DomainName:       "Default",
		Scope:            &gophercloud.AuthScope{ProjectID: ProjectDemo},
	}
}

// Session authenticates against the fake cloud.
func (c *Cloud) Session(ctx context.Context) (*cloud.Session, error) {
	return cloud.ConnectWith(ctx, "demo", c.AuthOptions(), gophercloud.EndpointOpts{Region: "RegionOne"})
}

// Calls returns the mutating requests received so far.
func (c *Cloud) Calls() []Call {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.calls)
}

type failure struct {
	method, path string
	code         int
	message      string
}

// Fail makes the next request whose method matches and whose path contains
// path fail like a real API would: an error document and a request ID.
func (c *Cloud) Fail(method, path string, code int, message string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fails = append(c.fails, failure{method, path, code, message})
}

// Lists returns how often a collection was listed.
func (c *Cloud) Lists(collection string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lists[collection]
}

// Get returns a copy of a stored object.
func (c *Cloud) Get(collection, id string) (map[string]any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, it := range c.data[collection] {
		if it["id"] == id {
			return maps.Clone(it), true
		}
	}
	return nil, false
}

// Set changes fields of a stored object (for tests).
func (c *Cloud) Set(collection, id string, fields map[string]any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, it := range c.data[collection] {
		if it["id"] == id {
			maps.Copy(it, fields)
		}
	}
}

// Drop removes a stored object without any checks (for tests).
func (c *Cloud) Drop(collection, id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.data[collection] = slices.DeleteFunc(c.data[collection], func(it map[string]any) bool { return it["id"] == id })
}

// --- HTTP --------------------------------------------------------------------

type route struct {
	collection string
	listKey    string
	itemKey    string // "" means the object is returned bare (Glance)
}

var routes = map[string]route{
	"compute/servers":                    {"servers", "servers", "server"},
	"compute/flavors":                    {"flavors", "flavors", "flavor"},
	"network/networks":                   {"networks", "networks", "network"},
	"network/subnets":                    {"subnets", "subnets", "subnet"},
	"network/ports":                      {"ports", "ports", "port"},
	"network/routers":                    {"routers", "routers", "router"},
	"network/floatingips":                {"floatingips", "floatingips", "floatingip"},
	"network/security-groups":            {"security_groups", "security_groups", "security_group"},
	"load-balancer/lbaas/loadbalancers":  {"loadbalancers", "loadbalancers", "loadbalancer"},
	"load-balancer/lbaas/listeners":      {"listeners", "listeners", "listener"},
	"load-balancer/lbaas/pools":          {"pools", "pools", "pool"},
	"load-balancer/lbaas/healthmonitors": {"healthmonitors", "healthmonitors", "healthmonitor"},
	"load-balancer/octavia/amphorae":     {"amphorae", "amphorae", "amphora"},
	"volume/volumes":                     {"volumes", "volumes", "volume"},
	"volume/snapshots":                   {"snapshots", "snapshots", "snapshot"},
	"volume/types":                       {"volume_types", "volume_types", "volume_type"},
	"image/images":                       {"images", "images", ""},
	"identity/projects":                  {"projects", "projects", "project"},
	"identity/users":                     {"users", "users", "user"},
}

func (c *Cloud) serve(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()

	body, _ := io.ReadAll(r.Body)
	w.Header().Set("X-Openstack-Request-Id", "req-"+ID(fmt.Sprint(r.Method, r.URL.Path, len(c.calls))))
	for i, f := range c.fails {
		if f.method == r.Method && strings.Contains(r.URL.Path, f.path) {
			c.fails = slices.Delete(c.fails, i, i+1)
			key := map[int]string{400: "badRequest", 403: "forbidden", 404: "itemNotFound", 409: "conflictingRequest"}[f.code]
			writeJSON(w, f.code, map[string]any{cmp.Or(key, "computeFault"): map[string]any{"code": f.code, "message": f.message}})
			return
		}
	}
	if r.Method != http.MethodGet && !strings.HasSuffix(r.URL.Path, "/auth/tokens") {
		c.calls = append(c.calls, Call{r.Method, r.URL.Path, string(body)})
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) == 0 {
		http.NotFound(w, r)
		return
	}
	service := parts[0]
	rest := parts[1:]
	// Unversioned endpoints answer with a version document (discovery).
	if len(rest) == 0 && r.Method == http.MethodGet {
		if v, ok := map[string]string{"network": "v2.0", "load-balancer": "v2.0", "image": "v2.16"}[service]; ok {
			writeJSON(w, 200, map[string]any{"versions": []any{map[string]any{
				"id": v, "status": "CURRENT",
				"links": []any{map[string]any{"rel": "self", "href": c.srv.URL + "/" + service + "/" + strings.Split(v, ".")[0] + "/"}},
			}}})
			return
		}
	}
	// Strip version (and Cinder's project) prefixes.
	switch service {
	case "identity", "network", "image":
		if len(rest) > 0 {
			rest = rest[1:]
		}
	case "compute":
		if len(rest) > 0 {
			rest = rest[1:]
		}
		if len(rest) == 0 {
			writeJSON(w, 200, map[string]any{"version": map[string]any{
				"id": "v2.1", "status": "CURRENT", "version": "2.79", "min_version": "2.1",
				"links": []any{map[string]any{"rel": "self", "href": c.srv.URL + "/compute/v2.1/"}},
			}})
			return
		}
	case "load-balancer":
		if len(rest) > 0 {
			rest = rest[1:]
		}
	case "volume":
		if len(rest) > 1 {
			rest = rest[1:] // strip v3
			if len(rest) > 1 && slices.Contains([]string{"volumes", "snapshots", "types"}, rest[1]) {
				rest = rest[1:] // project prefix of a project-scoped token
			}
		}
	}

	switch {
	case service == "identity" && strings.Join(rest, "/") == "auth/tokens" && r.Method == http.MethodPost:
		c.issueToken(w, body)
		return
	case service == "identity" && strings.Join(rest, "/") == "auth/projects":
		var out []map[string]any
		for _, p := range c.data["projects"] {
			if p["id"] != ProjectService || c.opts.Admin {
				out = append(out, p)
			}
		}
		writeJSON(w, 200, map[string]any{"projects": clean(out), "links": map[string]any{"next": nil}})
		return
	case service == "identity" && len(rest) >= 1 && rest[0] == "projects" && !c.opts.Admin:
		forbidden(w)
		return
	case service == "identity" && len(rest) >= 1 && rest[0] == "users" && !c.opts.Admin && (len(rest) < 2 || rest[1] != UserDemo):
		forbidden(w) // non-admins may only read themselves
		return
	}

	// Sub-resources and actions.
	if len(rest) >= 2 && rest[len(rest)-1] == "detail" {
		rest = rest[:len(rest)-1]
	}
	key := service + "/" + strings.Join(rest[:min(len(rest), prefixLen(service))], "/")
	rt, ok := routes[key]
	if !ok {
		writeJSON(w, 404, map[string]any{"itemNotFound": map[string]any{"message": "no route " + r.URL.Path}})
		return
	}
	tail := rest[prefixLen(service):]

	switch {
	case len(tail) == 0 && r.Method == http.MethodGet:
		c.list(w, r, rt)
	case len(tail) == 1 && r.Method == http.MethodGet:
		c.show(w, rt, tail[0])
	case len(tail) == 1 && r.Method == http.MethodDelete:
		c.delete(w, r, rt, tail[0])
	case len(tail) == 1 && r.Method == http.MethodPut:
		c.update(w, rt, tail[0], body)
	case len(tail) >= 2 && tail[1] == "os-instance-actions" && r.Method == http.MethodGet && rt.collection == "servers":
		c.instanceActions(w, tail[0], tail[2:])
	case len(tail) == 2 && tail[1] == "action" && r.Method == http.MethodPost && rt.collection == "servers":
		c.serverAction(w, tail[0], body)
	case len(tail) == 2 && tail[1] == "action" && r.Method == http.MethodPost:
		c.cinderAction(w, rt.collection, tail[0], body, r.Header.Get("OpenStack-API-Version"))
	case len(tail) == 2 && tail[1] == "failover" && r.Method == http.MethodPut:
		c.failover(w, rt, tail[0])
	case len(tail) == 3 && tail[1] == "os-volume_attachments" && r.Method == http.MethodDelete:
		c.detach(w, tail[0], tail[2])
	case len(tail) == 1 && r.Method == http.MethodPatch && rt.collection == "images":
		c.patchImage(w, tail[0], body)
	case len(tail) == 2 && tail[1] == "remove_router_interface" && r.Method == http.MethodPut:
		c.removeRouterInterface(w, tail[0], body)
	case len(tail) == 2 && tail[1] == "status" && r.Method == http.MethodGet && rt.collection == "loadbalancers":
		c.lbStatus(w, tail[0])
	case rt.collection == "pools" && len(tail) >= 2 && tail[1] == "members":
		c.members(w, r, tail)
	default:
		writeJSON(w, 404, map[string]any{"itemNotFound": map[string]any{"message": "unsupported " + r.Method + " " + r.URL.Path}})
	}
}

func prefixLen(service string) int {
	if service == "load-balancer" {
		return 2 // lbaas/<x> or octavia/amphorae
	}
	return 1
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func forbidden(w http.ResponseWriter) {
	writeJSON(w, 403, map[string]any{"forbidden": map[string]any{"code": 403, "message": "Policy does not allow this request to be performed."}})
}

// clean drops internal "_" keys before sending objects.
func clean(items []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, it := range items {
		out = append(out, cleanOne(it))
	}
	return out
}

func cleanOne(it map[string]any) map[string]any {
	c := maps.Clone(it)
	for k := range c {
		if strings.HasPrefix(k, "_") {
			delete(c, k)
		}
	}
	return c
}

func (c *Cloud) issueToken(w http.ResponseWriter, body []byte) {
	var req struct {
		Auth struct {
			Scope struct {
				Project struct {
					ID string `json:"id"`
				} `json:"project"`
				Domain struct {
					ID   string `json:"id"`
					Name string `json:"name"`
				} `json:"domain"`
			} `json:"scope"`
		} `json:"auth"`
	}
	_ = json.Unmarshal(body, &req)
	ep := func(typ, path string) map[string]any {
		return map[string]any{"type": typ, "id": typ, "name": typ, "endpoints": []any{map[string]any{
			"id": typ + "-public", "interface": "public", "region": "RegionOne", "region_id": "RegionOne", "url": c.srv.URL + path,
		}}}
	}
	catalog := func(blockStorage string) []any {
		return []any{
			ep("identity", "/identity/v3/"),
			ep("compute", "/compute/v2.1/"),
			ep("network", "/network/"),
			ep("load-balancer", "/load-balancer/"),
			ep("block-storage", blockStorage),
			ep("image", "/image/"),
		}
	}
	if req.Auth.Scope.Domain.ID != "" || req.Auth.Scope.Domain.Name != "" {
		// Domain-scoped token: only users with a role in the domain.
		if !c.opts.Admin {
			keystone401(w)
			return
		}
		c.token, c.domainScoped = "", true
		w.Header().Set("X-Subject-Token", "fake-domain-token")
		writeJSON(w, 201, map[string]any{"token": map[string]any{
			"methods":    []string{"password"},
			"expires_at": "2099-01-01T00:00:00.000000Z",
			"issued_at":  "2026-01-01T00:00:00.000000Z",
			"user":       map[string]any{"id": UserDemo, "name": "demo", "domain": map[string]any{"id": "default", "name": "Default"}},
			"roles":      []any{map[string]any{"id": "r-admin", "name": "admin"}},
			"catalog":    catalog("/volume/v3/"),
		}})
		return
	}
	pid := req.Auth.Scope.Project.ID
	if pid == "" {
		pid = ProjectDemo
	}
	var project map[string]any
	for _, p := range c.data["projects"] {
		if p["id"] == pid {
			project = p
		}
	}
	if project == nil {
		writeJSON(w, 401, map[string]any{"error": map[string]any{"code": 401, "message": "unknown project"}})
		return
	}
	if pid == ProjectService {
		// Like Keystone: no role in the project, so no project-scoped token.
		keystone401(w)
		return
	}
	c.token, c.domainScoped = pid, false
	roles := []any{map[string]any{"id": "r-member", "name": "member"}, map[string]any{"id": "r-reader", "name": "reader"}}
	if c.opts.Admin {
		roles = append(roles, map[string]any{"id": "r-admin", "name": "admin"})
	}
	w.Header().Set("X-Subject-Token", "fake-token-"+pid)
	writeJSON(w, 201, map[string]any{"token": map[string]any{
		"methods":    []string{"password"},
		"expires_at": "2099-01-01T00:00:00.000000Z",
		"issued_at":  "2026-01-01T00:00:00.000000Z",
		"user":       map[string]any{"id": UserDemo, "name": "demo", "domain": map[string]any{"id": "default", "name": "Default"}},
		"project":    map[string]any{"id": pid, "name": project["name"], "domain": map[string]any{"id": "default", "name": "Default"}},
		"roles":      roles,
		"catalog":    catalog("/volume/v3/" + pid + "/"),
	}})
}

// keystone401 answers like Keystone when the user lacks the role for the
// requested scope.
func keystone401(w http.ResponseWriter) {
	writeJSON(w, 401, map[string]any{"error": map[string]any{"code": 401, "message": "The request you have made requires authentication."}})
}

// visible applies project scoping the way the real services do.
func (c *Cloud) visible(rt route, it map[string]any, q url.Values) bool {
	if c.opts.Admin && c.domainScoped {
		return true // a domain-scoped admin token sees every project
	}
	owner := firstString(it, "project_id", "tenant_id", "os-vol-tenant-attr:tenant_id", "os-extended-snapshot-attributes:project_id", "owner")
	switch rt.collection {
	case "servers", "volumes", "snapshots":
		if q.Get("all_tenants") != "" && c.opts.Admin {
			return true
		}
		return owner == c.token
	case "images":
		return it["visibility"] == "public" || owner == c.token || c.opts.Admin
	case "flavors":
		return it["os-flavor-access:is_public"] == true || c.opts.Admin
	case "projects", "amphorae":
		return true
	}
	if c.opts.Admin {
		return true
	}
	if rt.collection == "ports" {
		// Like Neutron: network owners see every port on their networks.
		if _, n := c.find("networks", fmt.Sprint(it["network_id"])); n != nil && n["project_id"] == c.token {
			return true
		}
	}
	return owner == c.token || it["shared"] == true || it["router:external"] == true
}

func firstString(it map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := it[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

var ignoredParams = []string{"limit", "marker", "sort_key", "sort_dir", "all_tenants", "fields", "is_public", "page_reverse"}

func matches(it map[string]any, q url.Values) bool {
	for k, vals := range q {
		if slices.Contains(ignoredParams, k) {
			continue
		}
		for _, v := range vals {
			if !match(it, k, v) {
				return false
			}
		}
	}
	return true
}

func match(it map[string]any, k, v string) bool {
	switch k {
	case "fixed_ips":
		fk, fv, _ := strings.Cut(v, "=")
		ips, _ := it["fixed_ips"].([]any)
		return slices.ContainsFunc(ips, func(x any) bool { return x.(map[string]any)[fk] == fv })
	case "security_groups":
		sgs, _ := it["security_groups"].([]any)
		return slices.Contains(sgs, any(v))
	case "flavor":
		return it["_flavor_id"] == v
	case "image":
		img, _ := it["image"].(map[string]any)
		return img != nil && img["id"] == v
	case "tenant_id", "project_id":
		return firstString(it, "project_id", "tenant_id", "os-vol-tenant-attr:tenant_id", "os-extended-snapshot-attributes:project_id") == v
	case "loadbalancer_id":
		if _, ok := it[k]; !ok {
			return it["_lb"] == v
		}
	}
	return fmt.Sprint(it[k]) == v
}

func (c *Cloud) list(w http.ResponseWriter, r *http.Request, rt route) {
	if c.lists == nil {
		c.lists = map[string]int{}
	}
	c.lists[rt.collection]++
	q := r.URL.Query()
	if rt.collection == "amphorae" && !c.opts.Admin {
		forbidden(w)
		return
	}
	if q.Get("all_tenants") != "" && !c.opts.Admin && rt.collection == "servers" {
		forbidden(w)
		return
	}
	var out []map[string]any
	for _, it := range c.data[rt.collection] {
		if c.visible(rt, it, q) && matches(it, q) {
			out = append(out, it)
		}
	}
	resp := map[string]any{rt.listKey: clean(out)}
	if rt.collection == "projects" {
		resp["links"] = map[string]any{"next": nil}
	}
	writeJSON(w, 200, resp)
}

func (c *Cloud) find(collection, id string) (int, map[string]any) {
	for i, it := range c.data[collection] {
		if it["id"] == id {
			return i, it
		}
	}
	return -1, nil
}

func (c *Cloud) show(w http.ResponseWriter, rt route, id string) {
	if rt.collection == "amphorae" && !c.opts.Admin {
		forbidden(w)
		return
	}
	_, it := c.find(rt.collection, id)
	if it == nil || !c.visible(rt, it, url.Values{"all_tenants": {"1"}}) {
		writeJSON(w, 404, map[string]any{"itemNotFound": map[string]any{"code": 404, "message": rt.itemKey + " " + id + " could not be found."}})
		return
	}
	if rt.itemKey == "" {
		writeJSON(w, 200, cleanOne(it))
		return
	}
	writeJSON(w, 200, map[string]any{rt.itemKey: cleanOne(it)})
}

func (c *Cloud) remove(collection, id string) {
	c.data[collection] = slices.DeleteFunc(c.data[collection], func(it map[string]any) bool { return it["id"] == id })
}

func neutronError(w http.ResponseWriter, code int, typ, msg string) {
	writeJSON(w, code, map[string]any{"NeutronError": map[string]any{"type": typ, "message": msg, "detail": ""}})
}

var autoOwners = []string{"network:dhcp", "network:distributed"}

func portOnSubnet(p map[string]any, subnet string) bool {
	ips, _ := p["fixed_ips"].([]any)
	return slices.ContainsFunc(ips, func(x any) bool { return x.(map[string]any)["subnet_id"] == subnet })
}

func (c *Cloud) portsWhere(fn func(p map[string]any) bool) []map[string]any {
	var out []map[string]any
	for _, p := range c.data["ports"] {
		if fn(p) {
			out = append(out, p)
		}
	}
	return out
}

// blocked mimics the "in use" refusals of the real services.
func (c *Cloud) blocked(w http.ResponseWriter, coll string, it map[string]any) bool {
	id := it["id"]
	switch coll {
	case "networks":
		if len(c.portsWhere(func(p map[string]any) bool {
			return p["network_id"] == id && !slices.Contains(autoOwners, p["device_owner"].(string))
		})) > 0 {
			neutronError(w, 409, "NetworkInUse", fmt.Sprintf("Unable to complete operation on network %s. There are one or more ports still in use on the network.", id))
			return true
		}
	case "subnets":
		if len(c.portsWhere(func(p map[string]any) bool {
			return portOnSubnet(p, id.(string)) && !slices.Contains(autoOwners, p["device_owner"].(string))
		})) > 0 {
			neutronError(w, 409, "SubnetInUse", fmt.Sprintf("Unable to complete operation on subnet %s: One or more ports have an IP allocation from this subnet.", id))
			return true
		}
	case "routers":
		if len(c.portsWhere(func(p map[string]any) bool {
			return p["device_id"] == id && p["device_owner"] == "network:router_interface"
		})) > 0 {
			neutronError(w, 409, "RouterInUse", fmt.Sprintf("Router %s still has ports", id))
			return true
		}
	case "security_groups":
		if len(c.portsWhere(func(p map[string]any) bool {
			sgs, _ := p["security_groups"].([]any)
			return slices.Contains(sgs, id)
		})) > 0 {
			neutronError(w, 409, "SecurityGroupInUse", fmt.Sprintf("Security Group %s in use.", id))
			return true
		}
	case "ports":
		if owner := it["device_owner"]; owner == "network:router_interface" || owner == "network:router_gateway" {
			neutronError(w, 409, "PortInUse", fmt.Sprintf("Port %s cannot be deleted directly via the port API: has device owner %s.", id, owner))
			return true
		}
	case "snapshots":
		if st := it["status"]; st != "available" && st != "error" {
			writeJSON(w, 400, map[string]any{"badRequest": map[string]any{"code": 400, "message": "Invalid snapshot: Snapshot status must be available or error and must not be part of a group."}})
			return true
		}
	case "volumes":
		if st := it["status"].(string); st != "available" && st != "in-use" && !strings.HasPrefix(st, "error") {
			writeJSON(w, 400, map[string]any{"badRequest": map[string]any{"code": 400, "message": "Invalid volume: Volume status must be available or error or error_restoring or error_extending or error_managing and must not be migrating, attached, belong to a group, have snapshots or be disassociated from snapshots after volume transfer."}})
			return true
		}
		if att, _ := it["attachments"].([]any); len(att) > 0 {
			writeJSON(w, 400, map[string]any{"badRequest": map[string]any{"code": 400, "message": "Invalid volume: Volume status must be available or error or error_restoring or error_extending or error_managing and must not be migrating, attached, belong to a group, have snapshots or be disassociated from snapshots after volume transfer."}})
			return true
		}
		for _, sn := range c.data["snapshots"] {
			if sn["volume_id"] == id {
				writeJSON(w, 400, map[string]any{"badRequest": map[string]any{"code": 400, "message": "Invalid volume: Volume still has 1 dependent snapshots."}})
				return true
			}
		}
	case "images":
		if it["protected"] == true {
			writeJSON(w, 403, map[string]any{"message": "Image " + id.(string) + " is protected and cannot be deleted."})
			return true
		}
	}
	return false
}

func (c *Cloud) delete(w http.ResponseWriter, r *http.Request, rt route, id string) {
	_, it := c.find(rt.collection, id)
	if it == nil {
		writeJSON(w, 404, map[string]any{"itemNotFound": map[string]any{"message": "not found"}})
		return
	}
	if c.blocked(w, rt.collection, it) {
		return
	}
	switch rt.collection {
	case "servers":
		c.record(id, "delete")
		// Nova deletes the ports it created and detaches volumes.
		for _, p := range c.portsWhere(func(p map[string]any) bool { return p["device_id"] == id }) {
			c.removePort(p["id"].(string))
		}
		for _, v := range c.data["volumes"] {
			att, _ := v["attachments"].([]any)
			if slices.ContainsFunc(att, func(a any) bool { return a.(map[string]any)["server_id"] == id }) {
				v["attachments"], v["status"] = []any{}, "available"
			}
		}
	case "networks":
		c.data["subnets"] = slices.DeleteFunc(c.data["subnets"], func(s map[string]any) bool { return s["network_id"] == id })
		c.data["ports"] = slices.DeleteFunc(c.data["ports"], func(p map[string]any) bool { return p["network_id"] == id })
	}
	if rt.collection == "loadbalancers" {
		children := slices.ContainsFunc(c.data["listeners"], func(l map[string]any) bool { return l["_lb"] == id }) ||
			slices.ContainsFunc(c.data["pools"], func(p map[string]any) bool { return p["_lb"] == id })
		if children && r.URL.Query().Get("cascade") != "true" {
			writeJSON(w, 400, map[string]any{"faultcode": "Client", "faultstring": "Cannot delete Load Balancer " + id + " - it has children", "debuginfo": nil})
			return
		}
		for _, coll := range []string{"listeners", "pools", "members", "healthmonitors"} {
			c.data[coll] = slices.DeleteFunc(c.data[coll], func(x map[string]any) bool { return x["_lb"] == id })
		}
		// Octavia removes the VIP port and the amphorae with their VMs.
		if vip, _ := it["vip_port_id"].(string); vip != "" {
			c.removePort(vip)
		}
		for _, a := range c.data["amphorae"] {
			if a["loadbalancer_id"] == id {
				c.remove("servers", a["compute_id"].(string))
				for _, p := range c.portsWhere(func(p map[string]any) bool { return p["device_id"] == a["compute_id"] }) {
					c.removePort(p["id"].(string))
				}
			}
		}
		c.data["amphorae"] = slices.DeleteFunc(c.data["amphorae"], func(a map[string]any) bool { return a["loadbalancer_id"] == id })
	}
	c.remove(rt.collection, id)
	w.WriteHeader(http.StatusNoContent)
}

func (c *Cloud) update(w http.ResponseWriter, rt route, id string, body []byte) {
	_, it := c.find(rt.collection, id)
	if it == nil {
		writeJSON(w, 404, map[string]any{"itemNotFound": map[string]any{"message": "not found"}})
		return
	}
	var req map[string]map[string]any
	_ = json.Unmarshal(body, &req)
	for k, v := range req[rt.itemKey] {
		if v == nil {
			v = ""
		}
		it[k] = v
	}
	if rt.collection == "floatingips" && it["port_id"] == "" {
		it["fixed_ip_address"], it["status"], it["router_id"] = "", "DOWN", ""
	}
	if gw, ok := it["external_gateway_info"].(map[string]any); rt.collection == "routers" && ok && gw["network_id"] == nil {
		for _, p := range c.portsWhere(func(p map[string]any) bool {
			return p["device_id"] == id && p["device_owner"] == "network:router_gateway"
		}) {
			c.remove("ports", p["id"].(string))
		}
	}
	writeJSON(w, 200, map[string]any{rt.itemKey: cleanOne(it)})
}

func (c *Cloud) serverAction(w http.ResponseWriter, id string, body []byte) {
	_, it := c.find("servers", id)
	if it == nil {
		writeJSON(w, 404, map[string]any{"itemNotFound": map[string]any{"message": "not found"}})
		return
	}
	var req map[string]any
	_ = json.Unmarshal(body, &req)
	switch {
	case hasKey(req, "os-start"):
		it["status"], it["OS-EXT-STS:power_state"] = "ACTIVE", 1
		c.record(id, "start")
	case hasKey(req, "os-stop"):
		it["status"], it["OS-EXT-STS:power_state"] = "SHUTOFF", 4
		c.record(id, "stop")
	case hasKey(req, "reboot"):
		c.record(id, "reboot")
	case hasKey(req, "os-getConsoleOutput"):
		// The console grows by a line per request, so tails have news.
		if c.console == nil {
			c.console = map[string]int{}
		}
		c.console[id]++
		out := consoleLog(it["name"].(string))
		for i := 1; i <= c.console[id]; i++ {
			out += fmt.Sprintf("\n[%8.4f] cloud-init[812]: heartbeat %d", 60+float64(i)*5, i)
		}
		if opts, _ := req["os-getConsoleOutput"].(map[string]any); opts != nil {
			if n, ok := opts["length"].(float64); ok && n > 0 { // the last n lines, like Nova
				lines := strings.Split(out, "\n")
				out = strings.Join(lines[max(0, len(lines)-int(n)):], "\n")
			}
		}
		writeJSON(w, 200, map[string]any{"output": out})
		return
	default:
		writeJSON(w, 400, map[string]any{"badRequest": map[string]any{"message": "unsupported action"}})
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// record adds a Nova instance action, as the API does for every operation.
func (c *Cloud) record(server, action string) {
	now := time.Now().UTC().Format(tsActions)
	c.data["instance_actions"] = append(c.data["instance_actions"], map[string]any{
		"action": action, "instance_uuid": server, "request_id": "req-" + ID(fmt.Sprint(server, action, len(c.data["instance_actions"]))),
		"user_id": UserDemo, "project_id": c.token, "start_time": now, "updated_at": now, "message": nil,
		"events": []any{map[string]any{"event": "compute_" + strings.ReplaceAll(action, "-", "_") + "_instance",
			"start_time": now, "finish_time": now, "result": "Success", "host": "compute-07", "traceback": nil}},
	})
}

// instanceActions serves GET /servers/{id}/os-instance-actions[/{request}].
// Like Nova, it answers for deleted servers too.
func (c *Cloud) instanceActions(w http.ResponseWriter, server string, rest []string) {
	var actions []map[string]any
	for _, a := range c.data["instance_actions"] {
		if a["instance_uuid"] == server {
			actions = append(actions, a)
		}
	}
	if _, it := c.find("servers", server); it == nil && len(actions) == 0 {
		writeJSON(w, 404, map[string]any{"itemNotFound": map[string]any{"code": 404, "message": "Instance " + server + " could not be found."}})
		return
	}
	if len(rest) == 0 {
		var out []map[string]any
		for _, a := range slices.Backward(actions) { // newest first
			a = maps.Clone(a)
			delete(a, "events")
			out = append(out, a)
		}
		writeJSON(w, 200, map[string]any{"instanceActions": out})
		return
	}
	for _, a := range actions {
		if a["request_id"] == rest[0] {
			a = maps.Clone(a)
			if !c.opts.Admin { // tracebacks and hosts are admin-only
				var evs []any
				for _, e := range a["events"].([]any) {
					e := maps.Clone(e.(map[string]any))
					delete(e, "traceback")
					delete(e, "host")
					evs = append(evs, e)
				}
				a["events"] = evs
			}
			writeJSON(w, 200, map[string]any{"instanceAction": a})
			return
		}
	}
	writeJSON(w, 404, map[string]any{"itemNotFound": map[string]any{"code": 404, "message": "Action " + rest[0] + " not found"}})
}

func hasKey(m map[string]any, k string) bool {
	_, ok := m[k]
	return ok
}

func (c *Cloud) failover(w http.ResponseWriter, rt route, id string) {
	if rt.collection == "amphorae" && !c.opts.Admin {
		forbidden(w)
		return
	}
	_, it := c.find(rt.collection, id)
	if it == nil {
		writeJSON(w, 404, map[string]any{"faultstring": "not found"})
		return
	}
	if rt.collection == "loadbalancers" {
		it["provisioning_status"] = "PENDING_UPDATE"
	}
	w.WriteHeader(http.StatusAccepted)
}

func (c *Cloud) detach(w http.ResponseWriter, serverID, volumeID string) {
	_, vol := c.find("volumes", volumeID)
	if vol == nil {
		writeJSON(w, 404, map[string]any{"itemNotFound": map[string]any{"message": "not found"}})
		return
	}
	vol["attachments"], vol["status"] = []any{}, "available"
	if _, srv := c.find("servers", serverID); srv != nil {
		vols, _ := srv["os-extended-volumes:volumes_attached"].([]any)
		srv["os-extended-volumes:volumes_attached"] = slices.DeleteFunc(vols, func(v any) bool { return v.(map[string]any)["id"] == volumeID })
	}
	w.WriteHeader(http.StatusAccepted)
}

func (c *Cloud) members(w http.ResponseWriter, r *http.Request, tail []string) {
	poolID := tail[0]
	if _, p := c.find("pools", poolID); p == nil {
		writeJSON(w, 404, map[string]any{"faultstring": "pool not found"})
		return
	}
	switch {
	case len(tail) == 2 && r.Method == http.MethodGet:
		var out []map[string]any
		q := r.URL.Query()
		for _, m := range c.data["members"] {
			if m["_pool"] == poolID && matches(m, q) {
				out = append(out, m)
			}
		}
		writeJSON(w, 200, map[string]any{"members": clean(out)})
	case len(tail) == 3 && r.Method == http.MethodGet:
		_, m := c.find("members", tail[2])
		if m == nil || m["_pool"] != poolID {
			writeJSON(w, 404, map[string]any{"faultstring": "member not found"})
			return
		}
		writeJSON(w, 200, map[string]any{"member": cleanOne(m)})
	case len(tail) == 3 && r.Method == http.MethodDelete:
		c.remove("members", tail[2])
		w.WriteHeader(http.StatusNoContent)
	default:
		writeJSON(w, 404, map[string]any{"faultstring": "unsupported"})
	}
}

func consoleLog(name string) string {
	return fmt.Sprintf("[    0.000000] Linux version 6.8.0-49-generic\n[    1.234567] \x1b[32mOK\x1b[0m Started systemd-journald.service\n"+
		"Ubuntu 24.04.1 LTS %s ttyS0\n\n%s login: ", name, name)
}

// removePort deletes a port and disassociates floating IPs pointing at it.
func (c *Cloud) removePort(id string) {
	c.remove("ports", id)
	for _, f := range c.data["floatingips"] {
		if f["port_id"] == id {
			f["port_id"], f["fixed_ip_address"], f["status"], f["router_id"] = "", "", "DOWN", ""
		}
	}
}

func (c *Cloud) removeRouterInterface(w http.ResponseWriter, routerID string, body []byte) {
	var req struct {
		PortID   string `json:"port_id"`
		SubnetID string `json:"subnet_id"`
	}
	_ = json.Unmarshal(body, &req)
	for _, p := range c.portsWhere(func(p map[string]any) bool { return p["device_id"] == routerID }) {
		if p["id"] == req.PortID || (req.SubnetID != "" && portOnSubnet(p, req.SubnetID)) {
			// Like Neutron: refuse while floating IPs route through this subnet.
			for _, ip := range p["fixed_ips"].([]any) {
				_, sub := c.find("subnets", ip.(map[string]any)["subnet_id"].(string))
				if sub == nil {
					continue
				}
				_, cidr, _ := net.ParseCIDR(sub["cidr"].(string))
				for _, f := range c.data["floatingips"] {
					if fixed := net.ParseIP(fmt.Sprint(f["fixed_ip_address"])); f["router_id"] == routerID && f["port_id"] != "" && fixed != nil && cidr.Contains(fixed) {
						neutronError(w, 409, "RouterInterfaceInUseByFloatingIP", fmt.Sprintf("Router interface for subnet %s on router %s cannot be deleted, as it is required by one or more floating IPs.", sub["id"], routerID))
						return
					}
				}
			}
			c.remove("ports", p["id"].(string))
			writeJSON(w, 200, map[string]any{"id": routerID, "port_id": p["id"]})
			return
		}
	}
	neutronError(w, 404, "RouterInterfaceNotFound", "Router "+routerID+" does not have an interface with that id")
}

func (c *Cloud) patchImage(w http.ResponseWriter, id string, body []byte) {
	_, it := c.find("images", id)
	if it == nil {
		writeJSON(w, 404, map[string]any{"message": "not found"})
		return
	}
	var ops []struct {
		Op    string `json:"op"`
		Path  string `json:"path"`
		Value any    `json:"value"`
	}
	_ = json.Unmarshal(body, &ops)
	for _, op := range ops {
		if op.Op == "replace" || op.Op == "add" {
			it[strings.TrimPrefix(op.Path, "/")] = op.Value
		}
	}
	writeJSON(w, 200, cleanOne(it))
}

func (c *Cloud) lbStatus(w http.ResponseWriter, id string) {
	_, lb := c.find("loadbalancers", id)
	if lb == nil {
		writeJSON(w, 404, map[string]any{"faultstring": "not found"})
		return
	}
	common := func(m map[string]any) map[string]any {
		return map[string]any{"id": m["id"], "name": m["name"], "provisioning_status": m["provisioning_status"], "operating_status": m["operating_status"]}
	}
	var listeners []any
	for _, l := range c.data["listeners"] {
		if l["_lb"] != id {
			continue
		}
		ln := common(l)
		var pools []any
		for _, p := range c.data["pools"] {
			if p["id"] != l["default_pool_id"] {
				continue
			}
			pn := common(p)
			for _, hm := range c.data["healthmonitors"] {
				if hm["id"] == p["healthmonitor_id"] {
					m := common(hm)
					m["type"] = hm["type"]
					pn["health_monitor"] = m
				}
			}
			var members []any
			for _, m := range c.data["members"] {
				if m["_pool"] == p["id"] {
					mn := common(m)
					mn["address"], mn["protocol_port"] = m["address"], m["protocol_port"]
					members = append(members, mn)
				}
			}
			pn["members"] = members
			pools = append(pools, pn)
		}
		ln["pools"] = pools
		listeners = append(listeners, ln)
	}
	root := common(lb)
	root["listeners"] = listeners
	writeJSON(w, 200, map[string]any{"statuses": map[string]any{"loadbalancer": root}})
}

// cinderAction implements the Cinder volume/snapshot actions o9s uses.
func (c *Cloud) cinderAction(w http.ResponseWriter, coll, id string, body []byte, version string) {
	_, it := c.find(coll, id)
	if it == nil {
		writeJSON(w, 404, map[string]any{"itemNotFound": map[string]any{"message": "not found"}})
		return
	}
	var req map[string]map[string]any
	_ = json.Unmarshal(body, &req)
	admin := map[string]bool{"os-reset_status": true, "os-force_detach": true, "os-force_delete": true}
	code := http.StatusAccepted
	for action, args := range req {
		if action == "os-set_bootable" {
			code = http.StatusOK // the one Cinder action answering 200
		}
		if admin[action] && !c.opts.Admin {
			forbidden(w)
			return
		}
		switch action {
		case "os-reset_status":
			it["status"] = args["status"]
			if args["attach_status"] == "detached" {
				it["attachments"] = []any{}
			}
		case "os-force_detach":
			att, _ := it["attachments"].([]any)
			it["attachments"] = slices.DeleteFunc(att, func(a any) bool { return a.(map[string]any)["attachment_id"] == args["attachment_id"] })
			if len(it["attachments"].([]any)) == 0 {
				it["status"] = "available"
			}
		case "os-force_delete":
			c.remove(coll, id)
		case "os-extend":
			if it["status"] == "in-use" && !atLeast(version, 3, 42) {
				writeJSON(w, 400, map[string]any{"badRequest": map[string]any{"message": "Volume cannot be extended while in-use (needs microversion 3.42)"}})
				return
			}
			it["size"] = args["new_size"]
		case "os-set_bootable":
			it["bootable"] = fmt.Sprint(args["bootable"])
		case "os-retype":
			it["volume_type"] = args["new_type"]
		case "os-update_readonly_flag":
			meta, _ := it["metadata"].(map[string]any)
			if meta == nil {
				meta = map[string]any{}
			}
			meta["readonly"] = map[bool]string{true: "True", false: "False"}[args["readonly"] == true]
			it["metadata"] = meta
		default:
			writeJSON(w, 400, map[string]any{"badRequest": map[string]any{"message": "unsupported action " + action}})
			return
		}
	}
	w.WriteHeader(code)
}

// atLeast reports whether an "OpenStack-API-Version: volume 3.42" header
// asks for at least major.minor.
func atLeast(header string, major, minor int) bool {
	var maj, min int
	if _, err := fmt.Sscanf(strings.TrimPrefix(header, "volume "), "%d.%d", &maj, &min); err != nil {
		return false
	}
	return maj > major || maj == major && min >= minor
}
