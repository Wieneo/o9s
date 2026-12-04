package resource

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/snapshots"
	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/volumes"
	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/volumetypes"
	"github.com/gophercloud/gophercloud/v2/openstack/image/v2/images"

	"github.com/Wieneo/o9s/internal/cloud"
)

// Transitional Cinder states. A volume or snapshot sitting in one of them
// for longer than stuckAfter is considered stuck.
var transitionalStates = []string{"creating", "attaching", "detaching", "deleting", "extending", "reserved",
	"downloading", "uploading", "retyping", "backing-up", "restoring-backup", "maintenance", "awaiting-transfer", "migrating"}

// States offered by "reset state" (what `openstack volume set --state` accepts).
var (
	volumeStates   = []string{"available", "in-use", "error", "error_deleting", "error_extending", "creating", "deleting", "attaching", "detaching", "reserved", "maintenance"}
	snapshotStates = []string{"available", "error", "error_deleting", "creating", "deleting"}
)

// stuck reports whether a status has been transitional for too long.
func stuck(status string, updated time.Time) (string, bool) {
	if !slices.Contains(transitionalStates, status) || updated.IsZero() || time.Since(updated) < stuckAfter {
		return "", false
	}
	return fmt.Sprintf("stuck in %s for %s", status, Age(updated)), true
}

// VolumeStuck reports whether a volume is stuck in a transitional state.
func VolumeStuck(r Resource) (string, bool) {
	v, ok := r.Raw.(volumes.Volume)
	if !ok {
		return "", false
	}
	return stuck(v.Status, v.UpdatedAt)
}

// cinderAction posts an action gophercloud has no helper for, such as
// os-force_detach or os-update_readonly_flag.
func cinderAction(ctx context.Context, c *gophercloud.ServiceClient, collection, id string, body map[string]any) error {
	_, err := c.Post(ctx, c.ServiceURL(collection, id, "action"), body, nil, &gophercloud.RequestOpts{OkCodes: []int{200, 202}})
	return err
}

func blockStorage(fn func(ctx context.Context, c *gophercloud.ServiceClient, r Resource) error) func(context.Context, *cloud.Session, Resource) error {
	return func(ctx context.Context, s *cloud.Session, r Resource) error {
		c, err := s.BlockStorage(ctx)
		if err != nil {
			return err
		}
		return fn(ctx, c, r)
	}
}

// suggestVolumeState proposes the usual fix for a stuck volume. live is
// the number of attachments whose server still exists.
func suggestVolumeState(v volumes.Volume, live int) (status, attach string) {
	switch v.Status {
	case "detaching", "attaching", "reserved":
		if live == 0 {
			return "available", "detached"
		}
		return "in-use", "attached"
	case "available", "in-use", "error":
		return v.Status, "unchanged"
	}
	return "error", "unchanged"
}

// goneServers are the servers a volume is attached to (per Cinder) that no
// longer exist.
func goneServers(ctx context.Context, s *cloud.Session, v volumes.Volume) []string {
	var gone []string
	for _, a := range v.Attachments {
		if srv, _ := fetch(ctx, s, KindServer, a.ServerID); len(srv) == 1 && srv[0].Missing {
			gone = append(gone, Short(a.ServerID)+"…")
		}
	}
	return gone
}

// stateChoice is a reset-state answer; attach "" or "unchanged" keeps the
// attach status.
func stateChoice(key rune, status, attach string) Choice {
	label := status
	if attach != "" && attach != "unchanged" {
		label += " / " + attach
	}
	return Choice{Key: key, Label: label, Values: map[string]string{"status": status, "attach": cmp.Or(attach, "unchanged")}}
}

// withSuggestion puts the suggested answer first: an existing option with
// the same values is moved up, otherwise it gets key s.
func withSuggestion(opts []Choice, sug Choice) []Choice {
	sug.Suggested = true
	for i, o := range opts {
		if maps.Equal(o.Values, sug.Values) {
			sug.Key = o.Key
			return append([]Choice{sug}, slices.Delete(slices.Clone(opts), i, i+1)...)
		}
	}
	sug.Key = 's'
	return append([]Choice{sug}, opts...)
}

// volumeSetChoices: change one property – a single field to fill in, or a
// toggle that applies at once.
func volumeSetChoices(ctx context.Context, s *cloud.Session, r Resource) (Choices, error) {
	v := r.Raw.(volumes.Volume)
	bootable, readonly := v.Bootable == "true", strings.EqualFold(v.Metadata["readonly"], "true")
	mode := map[bool]string{true: "read-only", false: "read-write"}[readonly]
	boot := map[bool]string{true: "bootable", false: "not bootable"}[bootable]
	ch := Choices{
		Context: []string{fmt.Sprintf("%d GiB · %s · %s · %s", v.Size, cmp.Or(v.VolumeType, "no type"), boot, mode)},
		Options: []Choice{
			{Key: 'n', Label: "name…", Note: cmp.Or(v.Name, "(none)"), Ask: []Field{{Key: "name", Label: "Name", Value: v.Name}}},
			{Key: 'd', Label: "description…", Ask: []Field{{Key: "description", Label: "Description", Value: v.Description}}},
			{Key: 's', Label: "size…", Note: fmt.Sprintf("now %d GiB, can only grow", v.Size),
				Ask: []Field{{Key: "size", Label: "Size in GiB", Value: strconv.Itoa(v.Size)}}},
		},
		Other: "all fields…",
	}
	if types, err := volumeTypeNames(ctx, s); err == nil && len(types) > 1 {
		ch.Options = append(ch.Options, Choice{Key: 't', Label: "type…", Note: "retype, now " + cmp.Or(v.VolumeType, "none"),
			Ask: []Field{
				{Key: "type", Label: "Type", Value: v.VolumeType, Options: withFirst(types, v.VolumeType)},
				{Key: "migration", Label: "Migrate the data if the backend changes?", Value: "never", Options: []string{"never", "on-demand"}},
			}})
	}
	ch.Options = append(ch.Options,
		Choice{Key: 'b', Label: map[bool]string{true: "make not bootable", false: "make bootable"}[bootable],
			Values: map[string]string{"bootable": strconv.FormatBool(!bootable)}},
		Choice{Key: 'r', Label: map[bool]string{true: "make read-write", false: "make read-only"}[readonly],
			Values: map[string]string{"readonly": strconv.FormatBool(!readonly)}},
	)
	return ch, nil
}

// volumeStateChoices: what Cinder records and what o9s found, the state to
// reset to (based on whether the attached servers still exist) and the
// usual alternatives.
func volumeStateChoices(ctx context.Context, s *cloud.Session, r Resource) (Choices, error) {
	v := r.Raw.(volumes.Volume)
	gone := goneServers(ctx, s, v)
	live := len(v.Attachments) - len(gone)
	facts := fmt.Sprintf("Cinder: %s, %d attachment(s)", v.Status, len(v.Attachments))
	if why, ok := stuck(v.Status, v.UpdatedAt); ok {
		facts = "Cinder: " + why + fmt.Sprintf(", %d attachment(s)", len(v.Attachments))
	}
	ch := Choices{Context: []string{facts}}
	if len(gone) > 0 {
		ch.Context = append(ch.Context, "attached to deleted server "+strings.Join(gone, ", "))
	}
	ch.Context = append(ch.Context, "Only Cinder's database record changes – nothing happens on the storage backend.")
	ch.Options = []Choice{
		stateChoice('a', "available", "detached"),
		stateChoice('i', "in-use", "attached"),
		stateChoice('e', "error", "unchanged"),
	}
	if status, attach := suggestVolumeState(v, live); status != v.Status || attach != "unchanged" {
		sug := stateChoice(0, status, attach)
		switch {
		case len(gone) > 0 && live == 0:
			sug.Note = "the server is gone"
		case live == 0:
			sug.Note = "no attachment"
		default:
			sug.Note = "still attached to a server"
		}
		ch.Options = withSuggestion(ch.Options, sug)
	}
	return ch, nil
}

func snapshotStateChoices(_ context.Context, _ *cloud.Session, r Resource) (Choices, error) {
	sn := r.Raw.(snapshots.Snapshot)
	facts := "Cinder: " + sn.Status
	if why, ok := stuck(sn.Status, sn.UpdatedAt); ok {
		facts = "Cinder: " + why
	}
	ch := Choices{
		Context: []string{facts, "Only Cinder's database record changes – nothing happens on the storage backend."},
		Options: []Choice{stateChoice('a', "available", ""), stateChoice('e', "error", "")},
	}
	if _, ok := stuck(sn.Status, sn.UpdatedAt); ok {
		sug := stateChoice(0, "error", "")
		sug.Note = "then delete it again"
		if sn.Status == "creating" {
			sug.Note = "the snapshot never finished"
		}
		ch.Options = withSuggestion(ch.Options, sug)
	}
	return ch, nil
}

func withFirst(options []string, first string) []string {
	out := []string{first}
	for _, o := range options {
		if o != first {
			out = append(out, o)
		}
	}
	return out
}

func volumeTypeNames(ctx context.Context, s *cloud.Session) ([]string, error) {
	c, err := s.BlockStorage(ctx)
	if err != nil {
		return nil, err
	}
	pages, err := volumetypes.List(c, volumetypes.ListOpts{}).AllPages(ctx)
	if err != nil {
		return nil, err
	}
	all, err := volumetypes.ExtractVolumeTypes(pages)
	var names []string
	for _, t := range all {
		names = append(names, t.Name)
	}
	slices.Sort(names)
	return names, err
}

func volumeOps() []Action {
	return []Action{
		{
			ID: "set", Key: 'e', Name: "Set properties… (volume set)", Verb: "Updating", Single: true,
			Choices: volumeSetChoices,
			Form: func(ctx context.Context, s *cloud.Session, r Resource) (Form, error) {
				v := r.Raw.(volumes.Volume)
				types, err := volumeTypeNames(ctx, s)
				if err != nil || len(types) == 0 {
					types = nil // retype not possible without the list
				}
				fields := []Field{
					{Key: "name", Label: "Name", Value: v.Name},
					{Key: "description", Label: "Description", Value: v.Description},
					{Key: "size", Label: "Size (GiB, grow only)", Value: strconv.Itoa(v.Size)},
				}
				if types != nil {
					fields = append(fields,
						Field{Key: "type", Label: "Type", Value: v.VolumeType, Options: withFirst(types, v.VolumeType)},
						Field{Key: "migration", Label: "Retype migration policy", Value: "never", Options: []string{"never", "on-demand"}})
				}
				fields = append(fields,
					Field{Key: "bootable", Label: "Bootable", Bool: true, Value: strconv.FormatBool(v.Bootable == "true")},
					Field{Key: "readonly", Label: "Read-only", Bool: true, Value: strconv.FormatBool(strings.EqualFold(v.Metadata["readonly"], "true"))},
				)
				return Form{Intro: "Only changed fields are applied.", Fields: fields}, nil
			},
			RunWith: func(ctx context.Context, s *cloud.Session, r Resource, in map[string]string) error {
				c, err := s.BlockStorage(ctx)
				if err != nil {
					return err
				}
				v := r.Raw.(volumes.Volume)
				// Fields that are not given stay as they are (quick picks
				// change one thing).
				val := func(k, current string) string {
					if x, ok := in[k]; ok {
						return x
					}
					return current
				}
				in = map[string]string{
					"name": val("name", v.Name), "description": val("description", v.Description),
					"size": val("size", strconv.Itoa(v.Size)), "type": in["type"], "migration": val("migration", "never"),
					"bootable": val("bootable", strconv.FormatBool(v.Bootable == "true")),
					"readonly": val("readonly", strconv.FormatBool(strings.EqualFold(v.Metadata["readonly"], "true"))),
				}
				if in["name"] != v.Name || in["description"] != v.Description {
					name, desc := in["name"], in["description"]
					if err := volumes.Update(ctx, c, r.ID, volumes.UpdateOpts{Name: &name, Description: &desc}).Err; err != nil {
						return fmt.Errorf("rename: %w", err)
					}
				}
				if size, err := strconv.Atoi(strings.TrimSpace(in["size"])); err != nil {
					return fmt.Errorf("size %q is not a number", in["size"])
				} else if size < v.Size {
					return fmt.Errorf("volumes can only grow (%d → %d GiB)", v.Size, size)
				} else if size > v.Size {
					cc := *c
					if v.Status == "in-use" {
						cc.Microversion = "3.42" // online extend
					}
					if err := volumes.ExtendSize(ctx, &cc, r.ID, volumes.ExtendSizeOpts{NewSize: size}).ExtractErr(); err != nil {
						return fmt.Errorf("extend: %w", err)
					}
				}
				if t := in["type"]; t != "" && t != v.VolumeType {
					opts := volumes.ChangeTypeOpts{NewType: t, MigrationPolicy: volumes.MigrationPolicy(in["migration"])}
					if err := volumes.ChangeType(ctx, c, r.ID, opts).ExtractErr(); err != nil {
						return fmt.Errorf("retype: %w", err)
					}
				}
				if b := in["bootable"] == "true"; b != (v.Bootable == "true") {
					if err := volumes.SetBootable(ctx, c, r.ID, volumes.BootableOpts{Bootable: b}).ExtractErr(); err != nil {
						return fmt.Errorf("bootable: %w", err)
					}
				}
				if ro := in["readonly"] == "true"; ro != strings.EqualFold(v.Metadata["readonly"], "true") {
					if err := cinderAction(ctx, c, "volumes", r.ID, map[string]any{"os-update_readonly_flag": map[string]any{"readonly": ro}}); err != nil {
						return fmt.Errorf("read-only: %w", err)
					}
				}
				return nil
			},
		},
		{
			ID: "reset-state", Key: 'r', Name: "Reset state… (admin)", Verb: "Resetting state of",
			Choices: volumeStateChoices,
			Form: func(ctx context.Context, s *cloud.Session, r Resource) (Form, error) {
				v := r.Raw.(volumes.Volume)
				gone := goneServers(ctx, s, v)
				status, attach := suggestVolumeState(v, len(v.Attachments)-len(gone))
				intro := fmt.Sprintf("Only changes Cinder's database record (like `openstack volume set --state`); nothing happens on the storage backend. Currently: %s, %d attachment(s).", v.Status, len(v.Attachments))
				if why, ok := stuck(v.Status, v.UpdatedAt); ok {
					intro += " The volume is " + why + "."
				}
				if len(gone) > 0 {
					intro += " Attached to deleted server " + strings.Join(gone, ", ") + "."
				}
				return Form{Intro: intro, Fields: []Field{
					{Key: "status", Label: "State", Value: status, Options: withFirst(volumeStates, status)},
					{Key: "attach", Label: "Attach status", Value: attach, Options: withFirst([]string{"unchanged", "detached", "attached"}, attach)},
				}}, nil
			},
			RunWith: func(ctx context.Context, s *cloud.Session, r Resource, in map[string]string) error {
				c, err := s.BlockStorage(ctx)
				if err != nil {
					return err
				}
				opts := volumes.ResetStatusOpts{Status: in["status"]}
				if a := in["attach"]; a != "" && a != "unchanged" {
					opts.AttachStatus = a
				}
				return volumes.ResetStatus(ctx, c, r.ID, opts).ExtractErr()
			},
		},
		{
			ID: "force-detach", Key: 'F', Name: "Force detach (admin) – clear Cinder attachments", Verb: "Force-detaching", Danger: true,
			When: func(r Resource) bool { return len(r.Raw.(volumes.Volume).Attachments) > 0 },
			Run: blockStorage(func(ctx context.Context, c *gophercloud.ServiceClient, r Resource) error {
				for _, a := range r.Raw.(volumes.Volume).Attachments {
					id := a.AttachmentID
					if id == "" {
						id = a.ID
					}
					body := map[string]any{"os-force_detach": map[string]any{"attachment_id": id, "connector": nil}}
					if err := cinderAction(ctx, c, "volumes", r.ID, body); err != nil {
						return err
					}
				}
				return nil
			}),
		},
		{
			ID: "force-delete", Key: 'X', Name: "Force delete (admin) – regardless of state", Verb: "Force-deleting", Danger: true,
			Run: blockStorage(func(ctx context.Context, c *gophercloud.ServiceClient, r Resource) error {
				return volumes.ForceDelete(ctx, c, r.ID).ExtractErr()
			}),
		},
	}
}

func snapshotOps() []Action {
	return []Action{
		{
			ID: "reset-state", Key: 'r', Name: "Reset state… (admin)", Verb: "Resetting state of",
			Choices: snapshotStateChoices,
			Form: func(_ context.Context, _ *cloud.Session, r Resource) (Form, error) {
				sn := r.Raw.(snapshots.Snapshot)
				status := sn.Status
				if !slices.Contains([]string{"available", "error"}, status) {
					status = "error"
				}
				return Form{
					Intro:  fmt.Sprintf("Only changes Cinder's database record (like `openstack volume snapshot set --state`). Currently: %s.", sn.Status),
					Fields: []Field{{Key: "status", Label: "State", Value: status, Options: withFirst(snapshotStates, status)}},
				}, nil
			},
			RunWith: func(ctx context.Context, s *cloud.Session, r Resource, in map[string]string) error {
				c, err := s.BlockStorage(ctx)
				if err != nil {
					return err
				}
				return snapshots.ResetStatus(ctx, c, r.ID, snapshots.ResetStatusOpts{Status: in["status"]}).ExtractErr()
			},
		},
		{
			ID: "force-delete", Key: 'X', Name: "Force delete (admin) – regardless of state", Verb: "Force-deleting", Danger: true,
			Run: blockStorage(func(ctx context.Context, c *gophercloud.ServiceClient, r Resource) error {
				return snapshots.ForceDelete(ctx, c, r.ID).ExtractErr()
			}),
		},
	}
}

func init() {
	finalizers = append(finalizers, func() {
		registry[KindVolume].Actions = append(registry[KindVolume].Actions, volumeOps()...)
		registry[KindSnapshot].Actions = append(registry[KindSnapshot].Actions, snapshotOps()...)
		registry[KindSnapshot].PlanDelete = planSnapshot
		registry[KindImage].Actions = append(registry[KindImage].Actions, imageProtection(true), imageProtection(false))
	})
}

// resetStep resets a Cinder object to a deletable/usable state.
func resetVolumeStep(desc string, opts volumes.ResetStatusOpts, id string) Step {
	return Step{Desc: desc, Run: func(ctx context.Context, s *cloud.Session) error {
		c, err := s.BlockStorage(ctx)
		if err != nil {
			return err
		}
		return volumes.ResetStatus(ctx, c, id, opts).ExtractErr()
	}}
}

func resetSnapshotStep(sn snapshots.Snapshot) Step {
	return Step{
		Desc: fmt.Sprintf("reset snapshot %s from %s to error so it can be deleted (admin)", nameOrID(sn.Name, sn.ID), sn.Status),
		Run: func(ctx context.Context, s *cloud.Session) error {
			c, err := s.BlockStorage(ctx)
			if err != nil {
				return err
			}
			return snapshots.ResetStatus(ctx, c, sn.ID, snapshots.ResetStatusOpts{Status: "error"}).ExtractErr()
		},
	}
}

func nameOrID(name, id string) string {
	if name != "" {
		return name
	}
	return id
}

// deletableSnapshot reports whether Cinder accepts a delete in this state.
func deletableSnapshot(status string) bool { return status == "available" || status == "error" }

func planSnapshot(_ context.Context, _ *cloud.Session, r Resource) (DeletePlan, error) {
	var plan DeletePlan
	if sn := r.Raw.(snapshots.Snapshot); !deletableSnapshot(sn.Status) {
		plan.Steps = append(plan.Steps, resetSnapshotStep(sn))
	}
	return plan, nil
}

// imageProtection toggles Glance's delete protection.
func imageProtection(protect bool) Action {
	name, verb, key := "Unprotect", "Unprotecting", 'u'
	if protect {
		name, verb, key = "Protect against deletion", "Protecting", 'p'
	}
	return Action{
		ID: map[bool]string{true: "protect", false: "unprotect"}[protect], Key: key, Name: name, Verb: verb,
		When: func(r Resource) bool { return r.Raw.(images.Image).Protected != protect },
		Run: func(ctx context.Context, s *cloud.Session, r Resource) error {
			c, err := s.Image(ctx)
			if err != nil {
				return err
			}
			return images.Update(ctx, c, r.ID, images.UpdateOpts{images.ReplaceImageProtected{NewProtected: protect}}).Err
		},
	}
}
