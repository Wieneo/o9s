// Package cloud handles authentication and service clients for one OpenStack
// cloud/project scope.
package cloud

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack"
	"github.com/gophercloud/gophercloud/v2/openstack/config"
	"github.com/gophercloud/gophercloud/v2/openstack/identity/v3/tokens"
	"github.com/gophercloud/gophercloud/v2/openstack/utils"
)

// preferredComputeMicroversion is the newest Nova microversion o9s is tested
// against. 2.47+ embeds flavor details in servers, which saves lookups.
const preferredComputeMicroversion = "2.79"

// Options select which cloud to connect to.
type Options struct {
	// Cloud is a clouds.yaml entry. Empty means OS_CLOUD, then OS_* env vars.
	Cloud string
	// Region overrides the region from clouds.yaml / env.
	Region string
}

// Session is an authenticated connection scoped to one project.
type Session struct {
	CloudName   string
	Region      string
	UserName    string
	UserID      string
	UserDomain  string
	ProjectID   string
	ProjectName string
	Roles       []string

	ao       gophercloud.AuthOptions
	eo       gophercloud.EndpointOpts
	tls      *tls.Config
	provider *gophercloud.ProviderClient

	allProjects  atomic.Bool
	domainScoped bool // token scoped to the user's domain, lists must filter by project

	mu      sync.Mutex
	clients map[string]*gophercloud.ServiceClient

	memoMu sync.Mutex
	memo   map[string]memoEntry
	flight singleflight.Group
}

type memoEntry struct {
	at  time.Time
	val any
}

// Memo caches the result of fn under key for ttl. Concurrent callers for the
// same key share one call. Used for id→name lookups.
func (s *Session) Memo(ctx context.Context, key string, ttl time.Duration, fn func(context.Context) (any, error)) (any, error) {
	s.memoMu.Lock()
	if e, ok := s.memo[key]; ok && time.Since(e.at) < ttl {
		s.memoMu.Unlock()
		return e.val, nil
	}
	s.memoMu.Unlock()
	v, err, _ := s.flight.Do(key, func() (any, error) {
		// Another caller may have finished between the check above and Do.
		s.memoMu.Lock()
		if e, ok := s.memo[key]; ok && time.Since(e.at) < ttl {
			s.memoMu.Unlock()
			return e.val, nil
		}
		s.memoMu.Unlock()
		v, err := fn(ctx)
		if err != nil {
			return nil, err
		}
		s.memoMu.Lock()
		if s.memo == nil {
			s.memo = map[string]memoEntry{}
		}
		s.memo[key] = memoEntry{time.Now(), v}
		s.memoMu.Unlock()
		return v, nil
	})
	return v, err
}

// Remember stores v under key as if Memo had just computed it, so a later
// Memo call within its ttl reuses it.
func (s *Session) Remember(key string, v any) {
	s.memoMu.Lock()
	defer s.memoMu.Unlock()
	if s.memo == nil {
		s.memo = map[string]memoEntry{}
	}
	s.memo[key] = memoEntry{time.Now(), v}
}

// Recent returns what Memo or Remember stored under key within ttl,
// without computing anything.
func (s *Session) Recent(key string, ttl time.Duration) (any, bool) {
	s.memoMu.Lock()
	defer s.memoMu.Unlock()
	e, ok := s.memo[key]
	if !ok || time.Since(e.at) >= ttl {
		return nil, false
	}
	return e.val, true
}

// Forget drops all memoized lookups, e.g. on manual refresh.
func (s *Session) Forget() {
	s.memoMu.Lock()
	s.memo = nil
	s.memoMu.Unlock()
}

// Connect authenticates using clouds.yaml (when a cloud name is given or
// OS_CLOUD is set) or OS_* environment variables, e.g. from a sourced openrc.
func Connect(ctx context.Context, opts Options) (*Session, error) {
	src, err := resolveSource(opts)
	if err != nil {
		return nil, err
	}
	return authenticate(ctx, src.name, src.ao, src.eo, src.tls)
}

// ConnectWith authenticates with explicit options. Used by tests and demo mode.
func ConnectWith(ctx context.Context, name string, ao gophercloud.AuthOptions, eo gophercloud.EndpointOpts) (*Session, error) {
	return authenticate(ctx, name, ao, eo, nil)
}

func authenticate(ctx context.Context, name string, ao gophercloud.AuthOptions, eo gophercloud.EndpointOpts, tlsCfg *tls.Config) (*Session, error) {
	ao.AllowReauth = true
	provider, err := newProvider(ctx, ao, tlsCfg)
	if err != nil {
		return nil, fmt.Errorf("authenticating against %s: %w", ao.IdentityEndpoint, err)
	}
	s := &Session{
		CloudName: name,
		Region:    eo.Region,
		ao:        ao,
		eo:        eo,
		tls:       tlsCfg,
		provider:  provider,
		clients:   map[string]*gophercloud.ServiceClient{},
	}
	s.readToken()
	return s, nil
}

func newProvider(ctx context.Context, ao gophercloud.AuthOptions, tlsCfg *tls.Config) (*gophercloud.ProviderClient, error) {
	if tlsCfg != nil {
		return config.NewProviderClient(ctx, ao, config.WithTLSConfig(tlsCfg))
	}
	return config.NewProviderClient(ctx, ao)
}

// readToken extracts user, project and roles from the Keystone v3 token.
func (s *Session) readToken() {
	res, ok := s.provider.GetAuthResult().(tokens.CreateResult)
	if !ok {
		return
	}
	if u, err := res.ExtractUser(); err == nil && u != nil {
		s.UserName, s.UserID, s.UserDomain = u.Name, u.ID, u.Domain.Name
	}
	if p, err := res.ExtractProject(); err == nil && p != nil {
		s.ProjectID, s.ProjectName = p.ID, p.Name
	}
	if roles, err := res.ExtractRoles(); err == nil {
		for _, r := range roles {
			s.Roles = append(s.Roles, r.Name)
		}
		slices.Sort(s.Roles)
	}
}

// IsAdmin is a best-effort guess based on role names. The API remains the
// authority: o9s always handles 403s gracefully.
func (s *Session) IsAdmin() bool {
	for _, r := range s.Roles {
		if r == "admin" || strings.HasSuffix(r, "_admin") || strings.HasSuffix(r, ":admin") {
			return true
		}
	}
	return false
}

// AllProjects reports whether lists should span all projects (admin only).
func (s *Session) AllProjects() bool     { return s.allProjects.Load() }
func (s *Session) SetAllProjects(v bool) { s.allProjects.Store(v) }

// DomainScoped reports whether the token is scoped to the user's domain
// rather than a project, so lists must be filtered by project.
func (s *Session) DomainScoped() bool { return s.domainScoped }

// CanSwitchProject reports whether the credentials can be re-scoped.
func (s *Session) CanSwitchProject() bool {
	return s.ao.ApplicationCredentialID == "" && s.ao.ApplicationCredentialName == "" && s.ao.TokenID == ""
}

// WithProject returns a new session scoped to the given project. Keystone
// rejects a project-scoped token when the user has no role in the project
// (401 "requires authentication"), even for domain admins; in that case a
// domain admin gets a domain-scoped token instead and o9s filters lists by
// project.
func (s *Session) WithProject(ctx context.Context, projectID string) (*Session, error) {
	if !s.CanSwitchProject() {
		return nil, errors.New("application credentials and tokens are bound to one project")
	}
	ao := s.ao
	ao.Scope = &gophercloud.AuthScope{ProjectID: projectID}
	ao.TenantID, ao.TenantName = projectID, ""
	ns, err := authenticate(ctx, s.CloudName, ao, s.eo, s.tls)
	if err == nil {
		ns.SetAllProjects(false)
		return ns, nil
	}
	if !s.IsAdmin() || s.UserDomain == "" {
		return nil, err
	}
	dao := s.ao
	dao.Scope = &gophercloud.AuthScope{DomainName: s.UserDomain}
	dao.TenantID, dao.TenantName = "", ""
	ns, derr := authenticate(ctx, s.CloudName, dao, s.eo, s.tls)
	if derr != nil {
		return nil, err // the project-scope failure is the accurate one
	}
	ns.domainScoped = true
	ns.ProjectID = projectID
	ns.SetAllProjects(false)
	return ns, nil
}

func (s *Session) client(name string, mk func() (*gophercloud.ServiceClient, error)) (*gophercloud.ServiceClient, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.clients[name]; ok {
		return c, nil
	}
	c, err := mk()
	if err != nil {
		return nil, fmt.Errorf("%s service: %w", name, err)
	}
	s.clients[name] = c
	return c, nil
}

// Compute returns a Nova client with the best supported microversion.
func (s *Session) Compute(ctx context.Context) (*gophercloud.ServiceClient, error) {
	return s.client("compute", func() (*gophercloud.ServiceClient, error) {
		c, err := openstack.NewComputeV2(s.provider, s.eo)
		if err != nil {
			return nil, err
		}
		if mv, err := utils.GetSupportedMicroversions(ctx, c); err == nil {
			if ok, _ := mv.IsSupported(preferredComputeMicroversion); ok {
				c.Microversion = preferredComputeMicroversion
			} else if mv.MaxMajor == 2 && mv.MaxMinor > 1 {
				c.Microversion = fmt.Sprintf("%d.%d", mv.MaxMajor, mv.MaxMinor)
			}
		}
		return c, nil
	})
}

func (s *Session) Network(context.Context) (*gophercloud.ServiceClient, error) {
	return s.client("network", func() (*gophercloud.ServiceClient, error) {
		return openstack.NewNetworkV2(s.provider, s.eo)
	})
}

func (s *Session) LoadBalancer(context.Context) (*gophercloud.ServiceClient, error) {
	return s.client("load-balancer", func() (*gophercloud.ServiceClient, error) {
		return openstack.NewLoadBalancerV2(s.provider, s.eo)
	})
}

func (s *Session) BlockStorage(context.Context) (*gophercloud.ServiceClient, error) {
	return s.client("block-storage", func() (*gophercloud.ServiceClient, error) {
		return openstack.NewBlockStorageV3(s.provider, s.eo)
	})
}

func (s *Session) Image(context.Context) (*gophercloud.ServiceClient, error) {
	return s.client("image", func() (*gophercloud.ServiceClient, error) {
		return openstack.NewImageV2(s.provider, s.eo)
	})
}

func (s *Session) Identity(context.Context) (*gophercloud.ServiceClient, error) {
	return s.client("identity", func() (*gophercloud.ServiceClient, error) {
		return openstack.NewIdentityV3(s.provider, s.eo)
	})
}
