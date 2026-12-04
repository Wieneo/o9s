// Package resource defines the OpenStack resource kinds o9s knows about, how to
// list them, the actions available on them, and – most importantly – the
// relations (edges) between them.
package resource

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gophercloud/gophercloud/v2"
	"golang.org/x/sync/errgroup"

	"github.com/Wieneo/o9s/internal/cloud"
)

// Kind identifies a resource type.
type Kind string

const (
	KindServer        Kind = "server"
	KindFlavor        Kind = "flavor"
	KindImage         Kind = "image"
	KindVolume        Kind = "volume"
	KindSnapshot      Kind = "snapshot"
	KindNetwork       Kind = "network"
	KindSubnet        Kind = "subnet"
	KindPort          Kind = "port"
	KindRouter        Kind = "router"
	KindFloatingIP    Kind = "floatingip"
	KindSecGroup      Kind = "secgroup"
	KindLoadBalancer  Kind = "loadbalancer"
	KindListener      Kind = "listener"
	KindPool          Kind = "pool"
	KindMember        Kind = "member"
	KindHealthMonitor Kind = "healthmonitor"
	KindAmphora       Kind = "amphora"
	KindProject       Kind = "project"
	KindCloud         Kind = "cloud"
	KindCluster       Kind = "cluster" // Kubernetes cluster / Gardener shoot
)

// Ref identifies a single resource. ParentID is needed for sub-resources
// such as pool members.
type Ref struct {
	Kind     Kind
	ID       string
	ParentID string
}

// Resource is one OpenStack object, already rendered for display.
type Resource struct {
	Kind      Kind
	ID        string
	Name      string
	Status    string // drives colouring
	ProjectID string
	ParentID  string
	Created   time.Time
	Cells     []string // aligned with Spec.Columns
	Info      string   // short summary shown next to the name in trees
	Raw       any      // the gophercloud struct, shown by "describe"
	Missing   bool     // referenced by another resource but not found
	Note      string   // why it is listed, in find/orphans/consistency results
	Fix       string   // a suggested remedy, in consistency results
}

func (r Resource) Ref() Ref { return Ref{Kind: r.Kind, ID: r.ID, ParentID: r.ParentID} }

// Display is the name, falling back to the ID for unnamed resources.
func (r Resource) Display() string {
	if r.Name != "" {
		return r.Name
	}
	return r.ID
}

// Edge is a relation from one resource to others.
type Edge struct {
	Name string
	// Lazy edges are only resolved when the user expands them, because they
	// are expensive (e.g. scanning all pools for members pointing at a server).
	Lazy bool
	// Quiet edges disappear instead of showing an error when forbidden
	// (reverse lookups that only make sense for admins).
	Quiet bool
	// OnDelete, if set, says how the edge's targets are affected when the
	// source is deleted; the delete dialog lists them.
	OnDelete string
	Resolve  func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error)
}

// Action is an operation on a resource. All actions mutate state and are
// confirmed by the UI before running.
type Action struct {
	ID     string
	Key    rune
	Name   string
	Verb   string // progress text, e.g. "Rebooting"
	Danger bool
	// Single actions are not offered for several marked resources.
	Single bool
	When   func(r Resource) bool
	Run    func(ctx context.Context, s *cloud.Session, r Resource) error
	// Form, if set, asks for parameters (pre-filled with current values);
	// the UI then calls RunWith instead of Run.
	Form    func(ctx context.Context, s *cloud.Session, r Resource) (Form, error)
	RunWith func(ctx context.Context, s *cloud.Session, r Resource, values map[string]string) error
	// Choices, if set, offers ready-made parameters on single keys – a quick
	// pick in front of Form ("other…"). Also runs RunWith.
	Choices func(ctx context.Context, s *cloud.Session, r Resource) (Choices, error)
}

// Choices is a quick pick: what o9s found, then a few answers.
type Choices struct {
	Context []string // facts shown above the options
	Options []Choice
	Other   string // label of the entry that opens the full Form ("other…")
}

// Choice is one ready-made answer.
type Choice struct {
	Key       rune
	Label     string
	Note      string // why, e.g. "the server is gone"
	Suggested bool   // o9s recommends it: listed first, enter picks it
	Values    map[string]string
	Ask       []Field // asked for before running (e.g. the new size)
}

// Form describes the parameters of an action.
type Form struct {
	Intro  string // shown above the fields
	Fields []Field
}

// Field is one form input: a text field, a choice (Options) or a checkbox
// (Bool, values "true"/"false").
type Field struct {
	Key     string
	Label   string
	Value   string
	Options []string
	Bool    bool
}

// Spec describes a resource kind.
type Spec struct {
	Kind    Kind
	Plural  string
	Aliases []string
	Columns []string
	// Scoped kinds honour the project / all-projects toggle.
	Scoped  bool
	List    func(ctx context.Context, s *cloud.Session) ([]Resource, error)
	Get     func(ctx context.Context, s *cloud.Session, ref Ref) (Resource, error)
	Edges   []Edge
	Actions []Action
	// Logs returns console output (servers only).
	Logs func(ctx context.Context, s *cloud.Session, r Resource) (string, error)
	// PlanDelete adds kind specific cleanup steps and blockers to deletes.
	PlanDelete func(ctx context.Context, s *cloud.Session, r Resource) (DeletePlan, error)
}

// ActionsFor returns the actions applicable to r.
func (sp *Spec) ActionsFor(r Resource) []Action {
	var out []Action
	for _, a := range sp.Actions {
		if a.When == nil || a.When(r) {
			out = append(out, a)
		}
	}
	return out
}

// Action returns the action with the given ID if applicable to r.
func (sp *Spec) Action(id string, r Resource) (Action, bool) {
	for _, a := range sp.ActionsFor(r) {
		if a.ID == id {
			return a, true
		}
	}
	return Action{}, false
}

var (
	registry   = map[Kind]*Spec{}
	order      []Kind
	finalizers []func() // run once after all init()s, regardless of file order
	finalized  sync.Once
)

func finalize() {
	finalized.Do(func() {
		for _, fn := range finalizers {
			fn()
		}
	})
}

func register(sp *Spec) {
	if list, kind := sp.List, sp.Kind; list != nil {
		// Every fresh list is remembered for scans (see listed).
		sp.List = func(ctx context.Context, s *cloud.Session) ([]Resource, error) {
			rs, err := list(ctx, s)
			if err == nil {
				s.Remember(listKey(s, kind), slices.Clone(rs))
			}
			return rs, err
		}
	}
	registry[sp.Kind] = sp
	order = append(order, sp.Kind)
}

// SpecFor returns the spec of a kind.
func SpecFor(k Kind) *Spec {
	finalize()
	return registry[k]
}

// All returns all specs in registration order.
func All() []*Spec {
	finalize()
	out := make([]*Spec, 0, len(order))
	for _, k := range order {
		out = append(out, registry[k])
	}
	return out
}

// Lookup resolves a command such as "lb", "servers" or "amp" to a spec.
func Lookup(name string) *Spec {
	name = strings.ToLower(strings.TrimSpace(name))
	for _, sp := range All() {
		if name == string(sp.Kind) || name == sp.Plural || slices.Contains(sp.Aliases, name) {
			return sp
		}
	}
	return nil
}

// --- errors -----------------------------------------------------------------

// IsForbidden reports a 401/403 from any OpenStack API.
func IsForbidden(err error) bool {
	return gophercloud.ResponseCodeIs(err, http.StatusForbidden) || gophercloud.ResponseCodeIs(err, http.StatusUnauthorized)
}

var errNotFound = errors.New("not found")

// IsNotFound reports a 404 from any OpenStack API.
func IsNotFound(err error) bool {
	return errors.Is(err, errNotFound) || gophercloud.ResponseCodeIs(err, http.StatusNotFound)
}

// ShortError turns gophercloud's verbose errors into one line.
func ShortError(err error) string {
	switch {
	case err == nil:
		return ""
	case IsForbidden(err):
		if msg := apiMessage(err); msg != "" {
			return "forbidden: " + msg // usually names the policy
		}
		return "forbidden (insufficient privileges)"
	case IsNotFound(err):
		return "not found"
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	}
	var unexpected gophercloud.ErrUnexpectedResponseCode
	if errors.As(err, &unexpected) {
		body := strings.TrimSpace(string(unexpected.Body))
		if msg := extractMessage(body); msg != "" {
			body = msg
		}
		if len(body) > 200 {
			body = body[:200] + "…"
		}
		return fmt.Sprintf("HTTP %d: %s", unexpected.Actual, body)
	}
	msg := err.Error()
	if i := strings.IndexByte(msg, '\n'); i > 0 {
		msg = msg[:i]
	}
	return msg
}

// ErrorDetail is the whole story of an error, for the message log: the
// API's message, the status, the request and the request ID to look up in
// the service's logs.
func ErrorDetail(err error) string {
	if err == nil {
		return ""
	}
	var u gophercloud.ErrUnexpectedResponseCode
	if !errors.As(err, &u) {
		return err.Error()
	}
	var b strings.Builder
	if msg := apiMessage(err); msg != "" {
		b.WriteString(msg + "\n")
	} else if body := strings.TrimSpace(string(u.Body)); body != "" {
		b.WriteString(body + "\n")
	}
	fmt.Fprintf(&b, "HTTP %d %s · %s %s", u.Actual, http.StatusText(u.Actual), u.Method, u.URL)
	for _, h := range []string{"X-Openstack-Request-Id", "X-Compute-Request-Id", "X-Request-Id"} {
		if id := u.ResponseHeader.Get(h); id != "" {
			b.WriteString("\nrequest ID " + id)
			break
		}
	}
	return b.String()
}

// apiMessage is the message in an API error response, if any.
func apiMessage(err error) string {
	var u gophercloud.ErrUnexpectedResponseCode
	if !errors.As(err, &u) {
		return ""
	}
	return extractMessage(strings.TrimSpace(string(u.Body)))
}

// --- helpers ------------------------------------------------------------------

// listTTL is how long scans (orphans, consistency, clusters, find) reuse a
// list that was loaded recently – by the sidebar, the list you look at or
// another scan – instead of asking the API again. Long enough to cover the
// sidebar's startup on big clouds; a manual refresh (r) and every action
// drop these lists, so they never hide a change you made.
const listTTL = 2 * time.Minute

func listKey(s *cloud.Session, k Kind) string {
	return fmt.Sprintf("list:%s:%v", k, s.AllProjects())
}

// listed is Spec.List for scans: a recent result is reused, and concurrent
// scans needing the same list share one request.
func listed(ctx context.Context, s *cloud.Session, k Kind) ([]Resource, error) {
	rs, err := memo(ctx, s, listKey(s, k), listTTL, func(ctx context.Context) ([]Resource, error) {
		return SpecFor(k).List(ctx, s)
	})
	return slices.Clone(rs), err
}

// fetch gets resources by ID concurrently. IDs that 404 become Missing
// placeholders, which makes dangling references visible.
func fetch(ctx context.Context, s *cloud.Session, kind Kind, ids ...string) ([]Resource, error) {
	ids = uniq(ids)
	sp := SpecFor(kind)
	out := make([]Resource, len(ids))
	errs := make([]error, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Go(func() {
			r, err := sp.Get(ctx, s, Ref{Kind: kind, ID: id})
			if IsNotFound(err) {
				r, err = Missing(kind, id), nil
			}
			out[i], errs[i] = r, err
		})
	}
	wg.Wait()
	var ok []Resource
	for i := range out {
		if errs[i] == nil {
			ok = append(ok, out[i])
		}
	}
	return ok, errors.Join(errs...)
}

// Missing is a placeholder for a referenced resource that does not exist.
func Missing(kind Kind, id string) Resource {
	return Resource{Kind: kind, ID: id, Status: "NOT FOUND", Missing: true, Info: "referenced but not found"}
}

func uniq(ids []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, id := range ids {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// gather runs fns concurrently (bounded) and concatenates their results.
func gather(ctx context.Context, fns ...func(context.Context) ([]Resource, error)) ([]Resource, error) {
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(8)
	results := make([][]Resource, len(fns))
	for i, fn := range fns {
		g.Go(func() error {
			r, err := fn(ctx)
			results[i] = r
			return err
		})
	}
	err := g.Wait()
	var out []Resource
	seen := map[Ref]bool{}
	for _, rs := range results {
		for _, r := range rs {
			if !seen[r.Ref()] {
				seen[r.Ref()] = true
				out = append(out, r)
			}
		}
	}
	return out, err
}

// projectFilter is the project to filter lists by, or "" for all projects.
func projectFilter(s *cloud.Session) string {
	if s.AllProjects() {
		return ""
	}
	return s.ProjectID
}

// memo is a typed wrapper around Session.Memo.
func memo[T any](ctx context.Context, s *cloud.Session, key string, ttl time.Duration, fn func(context.Context) (T, error)) (T, error) {
	v, err := s.Memo(ctx, key, ttl, func(ctx context.Context) (any, error) { return fn(ctx) })
	if err != nil {
		var zero T
		return zero, err
	}
	return v.(T), nil
}

// Age renders a duration like k9s does: 42s, 5m, 3h, 12d, 2y.
func Age(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	case d < 2*365*24*time.Hour:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
	return fmt.Sprintf("%dy", int(d.Hours()/24/365))
}

// Short abbreviates a UUID for compact columns.
func Short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func nameOr(names map[string]string, id string) string {
	if n := names[id]; n != "" {
		return n
	}
	return id
}

func bytesHuman(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%dB", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f%ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func lbStatus(prov, oper string) string {
	if prov != "" && prov != "ACTIVE" {
		return prov
	}
	return oper
}
