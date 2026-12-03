//go:build live

package resource_test

// Read-only smoke test against a real cloud:
//
//	source openrc && go test -tags live -run TestLive -v ./internal/resource/
//
// It lists every kind, resolves every relation of the first item of each
// kind and plans (but never executes) its deletion. It never runs an action.

import (
	"context"
	"testing"
	"time"

	"github.com/Wieneo/o9s/internal/cloud"
	"github.com/Wieneo/o9s/internal/resource"
)

func TestLiveReadOnly(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	s, err := cloud.Connect(ctx, cloud.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("cloud=%s region=%s project=%s user=%s roles=%v admin=%v", s.CloudName, s.Region, s.ProjectName, s.UserName, s.Roles, s.IsAdmin())
	for _, sp := range resource.All() {
		if sp.List == nil || sp.Kind == resource.KindCloud {
			continue
		}
		start := time.Now()
		res, err := sp.List(ctx, s)
		t.Logf("%-15s %4d  %5dms  %s", sp.Plural, len(res), time.Since(start).Milliseconds(), resource.ShortError(err))
		if len(res) == 0 {
			continue
		}
		r := res[0]
		if _, ok := sp.Action("delete", r); ok {
			// Planning only reads; the plan is never executed here.
			p, err := resource.PlanDelete(ctx, s, r)
			var blockers []string
			for _, b := range p.Blockers {
				blockers = append(blockers, string(b.Res.Kind)+" "+b.Res.Display()+": "+b.Why)
			}
			var steps []string
			for _, st := range p.Steps {
				steps = append(steps, st.Desc)
			}
			t.Logf("    PLAN delete %s %q: steps=%q blockers=%q problems=%q err=%v", r.Kind, r.Display(), steps, blockers, p.Problems, err)
		}
		for _, e := range sp.Edges {
			start := time.Now()
			items, err := e.Resolve(ctx, s, r)
			t.Logf("    %s %q → %-20s %3d  %5dms  %s", r.Kind, r.Display(), e.Name, len(items), time.Since(start).Milliseconds(), resource.ShortError(err))
		}
	}
}

func TestLiveChecks(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	s, err := cloud.Connect(ctx, cloud.Options{})
	if err != nil {
		t.Fatal(err)
	}
	for name, check := range map[string]func(context.Context, *cloud.Session) ([]resource.Resource, error){
		"orphans": resource.Orphans, "consistency": resource.Inconsistencies,
	} {
		start := time.Now()
		rs, err := check(ctx, s)
		t.Logf("%s: %d findings in %dms %s", name, len(rs), time.Since(start).Milliseconds(), resource.ShortError(err))
		for _, r := range rs {
			t.Logf("    %s %s: %s → %s", r.Kind, r.Display(), r.Note, r.Fix)
		}
	}
}

func TestLiveHistory(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	s, err := cloud.Connect(ctx, cloud.Options{})
	if err != nil {
		t.Fatal(err)
	}
	srv, err := resource.SpecFor(resource.KindServer).List(ctx, s)
	if err != nil || len(srv) == 0 {
		t.Skipf("no servers: %v", err)
	}
	h, err := resource.ServerHistory(ctx, s, srv[0])
	t.Logf("history: %d actions, err=%v", len(h), err)
	for i, e := range h {
		if i == 5 {
			break
		}
		t.Logf("    %s %-16s user=%v project=%v failed=%v", e.Start.Format(time.DateTime), e.Action, e.User != "", e.Project != "", e.Failed)
	}
	if len(h) > 0 {
		evs, err := resource.ServerHistoryEvents(ctx, s, srv[0].ID, h[0].RequestID)
		t.Logf("events of newest: %d, err=%v", len(evs), err)
	}
}
