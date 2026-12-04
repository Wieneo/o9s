package resource_test

import (
	"context"
	"slices"
	"testing"

	fc "github.com/Wieneo/o9s/internal/fakecloud"
	"github.com/Wieneo/o9s/internal/resource"
)

// TestSwitchProjectDomainFallback: the user has no role in the target
// project, so Keystone rejects the project-scoped token; a domain admin
// falls back to a domain-scoped token and lists stay in the target project.
func TestSwitchProjectDomainFallback(t *testing.T) {
	_, s := setup(t, true)
	ctx := context.Background()

	ns, err := s.WithProject(ctx, fc.ProjectService)
	if err != nil {
		t.Fatalf("WithProject(%s): %v", fc.ProjectService, err)
	}
	if ns.ProjectID != fc.ProjectService || !ns.DomainScoped() {
		t.Fatalf("expected a domain-scoped session in %s, got ProjectID=%s DomainScoped=%v",
			fc.ProjectService, ns.ProjectID, ns.DomainScoped())
	}

	srv, err := resource.SpecFor(resource.KindServer).List(ctx, ns)
	if err != nil {
		t.Fatalf("servers: %v", err)
	}
	want := []string{fc.ServerAmp1, fc.ServerAmp2}
	slices.Sort(want)
	if got := ids(srv); !slices.Equal(got, want) {
		t.Errorf("servers in %s: %v, want %v", fc.ProjectService, got, want)
	}
	vols, err := resource.SpecFor(resource.KindVolume).List(ctx, ns)
	if err != nil {
		t.Fatalf("volumes: %v", err)
	}
	if len(vols) != 0 {
		t.Errorf("volumes in %s: %v, want none", fc.ProjectService, ids(vols))
	}

	// A project the user has a role in keeps a plain project-scoped session.
	nd, err := s.WithProject(ctx, fc.ProjectDemo)
	if err != nil {
		t.Fatalf("WithProject(%s): %v", fc.ProjectDemo, err)
	}
	if nd.DomainScoped() {
		t.Errorf("WithProject(%s) should be project-scoped", fc.ProjectDemo)
	}
}

// TestSwitchProjectNoRole: without a role in the domain there is no fallback.
func TestSwitchProjectNoRole(t *testing.T) {
	_, s := setup(t, false)
	if _, err := s.WithProject(context.Background(), fc.ProjectService); err == nil {
		t.Fatal("expected an error for a project the user has no role in")
	}
}
