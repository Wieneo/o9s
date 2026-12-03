package resource

import (
	"context"
	"encoding/json"
	"time"

	"github.com/gophercloud/gophercloud/v2/openstack/identity/v3/projects"

	"github.com/Wieneo/o9s/internal/cloud"
)

func init() {
	register(&Spec{
		Kind:    KindProject,
		Plural:  "projects",
		Aliases: []string{"project", "proj", "tenant", "tenants"},
		Columns: []string{"NAME", "ID", "DOMAIN", "ENABLED", "DESCRIPTION"},
		List: func(ctx context.Context, s *cloud.Session) ([]Resource, error) {
			all, err := projectList(ctx, s)
			if err != nil {
				return nil, err
			}
			out := make([]Resource, 0, len(all))
			for _, p := range all {
				out = append(out, projectRes(p))
			}
			return out, nil
		},
		Get: func(ctx context.Context, s *cloud.Session, ref Ref) (Resource, error) {
			c, err := s.Identity(ctx)
			if err != nil {
				return Resource{}, err
			}
			p, err := projects.Get(ctx, c, ref.ID).Extract()
			if err != nil {
				return Resource{}, err
			}
			return projectRes(*p), nil
		},
	})

	register(&Spec{
		Kind:    KindCloud,
		Plural:  "clouds",
		Aliases: []string{"cloud", "ctx", "context", "contexts"},
		Columns: []string{"NAME"},
		List: func(ctx context.Context, s *cloud.Session) ([]Resource, error) {
			var out []Resource
			for _, n := range cloud.CloudNames() {
				out = append(out, Resource{Kind: KindCloud, ID: n, Name: n, Cells: []string{n}, Raw: map[string]string{"name": n}})
			}
			return out, nil
		},
		Get: func(ctx context.Context, s *cloud.Session, ref Ref) (Resource, error) {
			return Resource{Kind: KindCloud, ID: ref.ID, Name: ref.ID, Cells: []string{ref.ID}}, nil
		},
	})
}

// projectList returns the projects the user can scope to; admins in
// all-projects mode see every project.
func projectList(ctx context.Context, s *cloud.Session) ([]projects.Project, error) {
	c, err := s.Identity(ctx)
	if err != nil {
		return nil, err
	}
	if s.AllProjects() {
		if pages, err := projects.List(c, projects.ListOpts{}).AllPages(ctx); err == nil {
			return projects.ExtractProjects(pages)
		}
	}
	pages, err := projects.ListAvailable(c).AllPages(ctx)
	if err != nil {
		return nil, err
	}
	return projects.ExtractProjects(pages)
}

func projectRes(p projects.Project) Resource {
	status := "enabled"
	if !p.Enabled {
		status = "disabled"
	}
	return Resource{
		Kind:   KindProject,
		ID:     p.ID,
		Name:   p.Name,
		Status: status,
		Cells:  []string{p.Name, p.ID, p.DomainID, yesNo(p.Enabled), p.Description},
		Info:   p.Description,
		Raw:    p,
	}
}

// ProjectNames maps project IDs to names for the PROJECT column. Best effort:
// non-admins only see their own projects.
func ProjectNames(ctx context.Context, s *cloud.Session) map[string]string {
	m, _ := memo(ctx, s, "project-names", 5*time.Minute, func(ctx context.Context) (map[string]string, error) {
		m := map[string]string{s.ProjectID: s.ProjectName}
		c, err := s.Identity(ctx)
		if err != nil {
			return m, nil
		}
		for _, list := range []func() ([]projects.Project, error){
			func() ([]projects.Project, error) {
				pages, err := projects.List(c, projects.ListOpts{}).AllPages(ctx)
				if err != nil {
					return nil, err
				}
				return projects.ExtractProjects(pages)
			},
			func() ([]projects.Project, error) {
				pages, err := projects.ListAvailable(c).AllPages(ctx)
				if err != nil {
					return nil, err
				}
				return projects.ExtractProjects(pages)
			},
		} {
			if all, err := list(); err == nil {
				for _, p := range all {
					m[p.ID] = p.Name
				}
				break
			}
		}
		return m, nil
	})
	return m
}

// extractMessage pulls the human readable message out of an OpenStack error
// body, e.g. {"NeutronError": {"message": "..."}} or {"faultstring": "..."}.
func extractMessage(body string) string {
	var doc map[string]any
	if json.Unmarshal([]byte(body), &doc) != nil {
		return ""
	}
	pick := func(m map[string]any) string {
		for _, k := range []string{"message", "faultstring", "description", "detail"} {
			if v, ok := m[k].(string); ok && v != "" {
				return v
			}
		}
		return ""
	}
	if msg := pick(doc); msg != "" {
		return msg
	}
	for _, v := range doc {
		if m, ok := v.(map[string]any); ok {
			if msg := pick(m); msg != "" {
				return msg
			}
		}
	}
	return ""
}

// Projects lists the projects the user can switch to: every project an
// admin may see, otherwise the ones the user has a role in.
func Projects(ctx context.Context, s *cloud.Session) ([]Resource, error) {
	c, err := s.Identity(ctx)
	if err != nil {
		return nil, err
	}
	var all []projects.Project
	if pages, err := projects.List(c, projects.ListOpts{}).AllPages(ctx); err == nil {
		all, _ = projects.ExtractProjects(pages)
	}
	if len(all) == 0 {
		pages, err := projects.ListAvailable(c).AllPages(ctx)
		if err != nil {
			return nil, err
		}
		if all, err = projects.ExtractProjects(pages); err != nil {
			return nil, err
		}
	}
	out := make([]Resource, 0, len(all))
	for _, p := range all {
		out = append(out, projectRes(p))
	}
	return out, nil
}
