package resource_test

import (
	"context"
	"strings"
	"testing"

	fc "github.com/Wieneo/o9s/internal/fakecloud"
	"github.com/Wieneo/o9s/internal/resource"
)

func TestServerHistory(t *testing.T) {
	_, s := setup(t, true)
	ctx := context.Background()
	h, err := resource.ServerHistory(ctx, s, get(t, s, resource.KindServer, fc.ServerWeb1))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range h {
		got = append(got, e.Action+" by "+e.User+"/"+e.Project)
	}
	// Newest first; users resolved via Keystone; the acting user's project
	// is named when it is not the server's.
	want := []string{"reboot by oncall/", "live-migration by admin/service", "live-migration by admin/service", "create by demo/"}
	if strings.Join(got, ", ") != strings.Join(want, ", ") {
		t.Fatalf("history:\n got %v\nwant %v", got, want)
	}
	if h[1].Failed || !h[2].Failed {
		t.Errorf("failed migration not flagged: %+v", h[1:3])
	}

	evs, err := resource.ServerHistoryEvents(ctx, s, fc.ServerWeb1, h[2].RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 2 || evs[1].Name != "compute_live_migration" || evs[1].Result != "Error" || evs[1].Host != "compute-03" ||
		!strings.Contains(evs[1].Traceback, "memory copy did not converge") {
		t.Errorf("events: %+v", evs)
	}

	// Deleted servers keep their history: who deleted the amphora VM?
	h, err = resource.ServerHistory(ctx, s, resource.Missing(resource.KindServer, fc.ServerGone))
	if err != nil || len(h) != 2 || h[0].Action != "delete" || h[0].User != "octavia" {
		t.Fatalf("deleted server: %+v %v", h, err)
	}
}

func TestServerHistoryNonAdmin(t *testing.T) {
	_, s := setup(t, false)
	h, err := resource.ServerHistory(context.Background(), s, get(t, s, resource.KindServer, fc.ServerWeb1))
	if err != nil {
		t.Fatal(err)
	}
	// Keystone only tells non-admins about themselves.
	users := map[string]string{}
	for _, e := range h {
		users[e.Action] = e.User
	}
	if users["create"] != "demo" || users["reboot"] != "" {
		t.Errorf("user names: %v", users)
	}
	evs, err := resource.ServerHistoryEvents(context.Background(), s, fc.ServerWeb1, h[0].RequestID)
	if err != nil || len(evs) != 1 || evs[0].Host != "" || evs[0].Traceback != "" {
		t.Errorf("non-admin events should lack host/traceback: %+v %v", evs, err)
	}
}
