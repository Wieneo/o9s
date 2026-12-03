package resource

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"

	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/instanceactions"
	"github.com/gophercloud/gophercloud/v2/openstack/identity/v3/users"

	"github.com/Wieneo/o9s/internal/cloud"
)

// HistoryEntry is one Nova instance action: who did what to a server, and
// when. Nova keeps them for deleted servers too, which answers "who deleted
// it?".
type HistoryEntry struct {
	Action    string // create, reboot, live-migration, resize, delete, …
	RequestID string
	UserID    string
	User      string // name when Keystone tells us, else empty
	Project   string // the acting user's project, when it is not the server's
	Failed    bool   // Nova recorded an error
	Message   string
	Start     time.Time
}

// HistoryEvent is one step of an action as nova-compute ran it.
type HistoryEvent struct {
	Name      string
	Result    string // Success, Error or empty while running
	Host      string // admin, or from microversion 2.62
	Traceback string // admin only
	Start     time.Time
	Finish    time.Time
}

// ServerHistory lists a server's instance actions, newest first. r may be a
// Missing placeholder: Nova still has the history of deleted servers.
func ServerHistory(ctx context.Context, s *cloud.Session, r Resource) ([]HistoryEntry, error) {
	c, err := s.Compute(ctx)
	if err != nil {
		return nil, err
	}
	pages, err := instanceactions.List(c, r.ID, nil).AllPages(ctx)
	if err != nil {
		return nil, err
	}
	actions, err := instanceactions.ExtractInstanceActions(pages)
	if err != nil {
		return nil, err
	}
	names := userNames(ctx, s, actions)
	var projects map[string]string
	out := make([]HistoryEntry, 0, len(actions))
	for _, a := range actions {
		e := HistoryEntry{Action: a.Action, RequestID: a.RequestID, UserID: a.UserID, User: names[a.UserID],
			Failed: a.Message != "", Message: a.Message, Start: a.StartTime}
		if a.ProjectID != "" && r.ProjectID != "" && a.ProjectID != r.ProjectID {
			if projects == nil {
				projects = ProjectNames(ctx, s)
			}
			e.Project = cmp.Or(projects[a.ProjectID], Short(a.ProjectID)+"…")
		}
		out = append(out, e)
	}
	slices.SortStableFunc(out, func(a, b HistoryEntry) int { return b.Start.Compare(a.Start) })
	return out, nil
}

// ServerHistoryEvents returns the steps of one action.
func ServerHistoryEvents(ctx context.Context, s *cloud.Session, serverID, requestID string) ([]HistoryEvent, error) {
	c, err := s.Compute(ctx)
	if err != nil {
		return nil, err
	}
	d, err := instanceactions.Get(ctx, c, serverID, requestID).Extract()
	if err != nil {
		return nil, err
	}
	var out []HistoryEvent
	if d.Events != nil {
		for _, ev := range *d.Events {
			e := HistoryEvent{Name: ev.Event, Result: ev.Result, Traceback: ev.Traceback, Start: ev.StartTime, Finish: ev.FinishTime}
			if ev.Host != nil {
				e.Host = *ev.Host
			}
			out = append(out, e)
		}
	}
	slices.SortStableFunc(out, func(a, b HistoryEvent) int { return a.Start.Compare(b.Start) })
	return out, nil
}

// userNames resolves user IDs via Keystone. Non-admins may only look up
// themselves; other IDs stay unresolved.
func userNames(ctx context.Context, s *cloud.Session, actions []instanceactions.InstanceAction) map[string]string {
	names := map[string]string{s.UserID: s.UserName}
	var ids []string
	for _, a := range actions {
		if _, ok := names[a.UserID]; !ok && a.UserID != "" && !slices.Contains(ids, a.UserID) {
			ids = append(ids, a.UserID)
		}
	}
	if len(ids) == 0 {
		return names
	}
	c, err := s.Identity(ctx)
	if err != nil {
		return names
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for _, id := range ids {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			name, err := memo(ctx, s, "user:"+id, time.Hour, func(ctx context.Context) (string, error) {
				u, err := users.Get(ctx, c, id).Extract()
				if err != nil {
					return "", err
				}
				return u.Name, nil
			})
			if err == nil {
				mu.Lock()
				names[id] = name
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return names
}
