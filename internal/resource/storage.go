package resource

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/snapshots"
	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/volumes"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/volumeattach"
	"github.com/gophercloud/gophercloud/v2/openstack/image/v2/images"

	"github.com/Wieneo/o9s/internal/cloud"
)

func init() {
	register(&Spec{
		Kind:    KindVolume,
		Plural:  "volumes",
		Aliases: []string{"vol", "vols", "volume"},
		Columns: []string{"NAME", "ID", "STATUS", "SIZE", "TYPE", "BOOTABLE", "ATTACHED TO", "AZ", "AGE"},
		Scoped:  true,
		List: func(ctx context.Context, s *cloud.Session) ([]Resource, error) {
			c, err := s.BlockStorage(ctx)
			if err != nil {
				return nil, err
			}
			pages, err := volumes.List(c, volumes.ListOpts{AllTenants: s.AllProjects(), TenantID: projectFilter(s)}).AllPages(ctx)
			if err != nil {
				return nil, err
			}
			all, err := volumes.ExtractVolumes(pages)
			if err != nil {
				return nil, err
			}
			var names map[string]string
			if slices.ContainsFunc(all, func(v volumes.Volume) bool { return len(v.Attachments) > 0 }) {
				names, _ = serverNames(ctx, s)
			}
			out := make([]Resource, 0, len(all))
			for _, v := range all {
				out = append(out, volumeRes(v, names))
			}
			return out, nil
		},
		Get: func(ctx context.Context, s *cloud.Session, ref Ref) (Resource, error) {
			c, err := s.BlockStorage(ctx)
			if err != nil {
				return Resource{}, err
			}
			v, err := volumes.Get(ctx, c, ref.ID).Extract()
			if err != nil {
				return Resource{}, err
			}
			return volumeRes(*v, nil), nil
		},
		Edges: []Edge{
			{Name: "Attached to", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				var ids []string
				for _, a := range r.Raw.(volumes.Volume).Attachments {
					ids = append(ids, a.ServerID)
				}
				return fetch(ctx, s, KindServer, ids...)
			}},
			{Name: "Snapshots", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return snapshotsWhere(ctx, s, snapshots.ListOpts{VolumeID: r.ID, AllTenants: s.AllProjects()})
			}},
			{Name: "Source image", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return fetch(ctx, s, KindImage, r.Raw.(volumes.Volume).VolumeImageMetadata["image_id"])
			}},
			{Name: "Source snapshot", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return fetch(ctx, s, KindSnapshot, r.Raw.(volumes.Volume).SnapshotID)
			}},
			{Name: "Source volume", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return fetch(ctx, s, KindVolume, r.Raw.(volumes.Volume).SourceVolID)
			}},
		},
		Actions: []Action{
			{ID: "detach", Key: 'x', Name: "Detach from all servers", Verb: "Detaching",
				When: func(r Resource) bool { return len(r.Raw.(volumes.Volume).Attachments) > 0 },
				Run: func(ctx context.Context, s *cloud.Session, r Resource) error {
					c, err := s.Compute(ctx)
					if err != nil {
						return err
					}
					for _, a := range r.Raw.(volumes.Volume).Attachments {
						if err := volumeattach.Delete(ctx, c, a.ServerID, r.ID).ExtractErr(); err != nil {
							return err
						}
					}
					return nil
				}},
			{ID: "delete", Key: 'd', Name: "Delete", Verb: "Deleting", Danger: true,
				Run: func(ctx context.Context, s *cloud.Session, r Resource) error {
					c, err := s.BlockStorage(ctx)
					if err != nil {
						return err
					}
					return volumes.Delete(ctx, c, r.ID, volumes.DeleteOpts{}).ExtractErr()
				}},
		},
	})

	register(&Spec{
		Kind:    KindSnapshot,
		Plural:  "snapshots",
		Aliases: []string{"snap", "snaps", "snapshot"},
		Columns: []string{"NAME", "ID", "STATUS", "SIZE", "VOLUME", "AGE"},
		Scoped:  true,
		List: func(ctx context.Context, s *cloud.Session) ([]Resource, error) {
			return snapshotsWhere(ctx, s, snapshots.ListOpts{AllTenants: s.AllProjects()})
		},
		Get: func(ctx context.Context, s *cloud.Session, ref Ref) (Resource, error) {
			c, err := s.BlockStorage(ctx)
			if err != nil {
				return Resource{}, err
			}
			sn, err := snapshots.Get(ctx, c, ref.ID).Extract()
			if err != nil {
				return Resource{}, err
			}
			return snapshotRes(*sn), nil
		},
		Edges: []Edge{
			{Name: "Volume", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return fetch(ctx, s, KindVolume, r.Raw.(snapshots.Snapshot).VolumeID)
			}},
		},
		Actions: []Action{
			{ID: "delete", Key: 'd', Name: "Delete", Verb: "Deleting", Danger: true,
				Run: func(ctx context.Context, s *cloud.Session, r Resource) error {
					c, err := s.BlockStorage(ctx)
					if err != nil {
						return err
					}
					return snapshots.Delete(ctx, c, r.ID).ExtractErr()
				}},
		},
	})

	register(&Spec{
		Kind:    KindImage,
		Plural:  "images",
		Aliases: []string{"img", "imgs", "image"},
		Columns: []string{"NAME", "ID", "STATUS", "VISIBILITY", "FORMAT", "SIZE", "MIN DISK", "AGE"},
		List: func(ctx context.Context, s *cloud.Session) ([]Resource, error) {
			c, err := s.Image(ctx)
			if err != nil {
				return nil, err
			}
			opts := images.ListOpts{Limit: 1000}
			// A domain-scoped token sees every project's images; the owner
			// filter is the closest match for a project view.
			if s.DomainScoped() {
				opts.Owner = projectFilter(s)
			}
			pages, err := images.List(c, opts).AllPages(ctx)
			if err != nil {
				return nil, err
			}
			all, err := images.ExtractImages(pages)
			if err != nil {
				return nil, err
			}
			out := make([]Resource, 0, len(all))
			for _, img := range all {
				out = append(out, imageRes(img))
			}
			return out, nil
		},
		Get: func(ctx context.Context, s *cloud.Session, ref Ref) (Resource, error) {
			c, err := s.Image(ctx)
			if err != nil {
				return Resource{}, err
			}
			img, err := images.Get(ctx, c, ref.ID).Extract()
			if err != nil {
				return Resource{}, err
			}
			return imageRes(*img), nil
		},
		Edges: []Edge{
			{Name: "Servers", Resolve: func(ctx context.Context, s *cloud.Session, r Resource) ([]Resource, error) {
				return serversWhere(ctx, s, servers.ListOpts{Image: r.ID, AllTenants: s.AllProjects()})
			}},
		},
		Actions: []Action{
			{ID: "delete", Key: 'd', Name: "Delete", Verb: "Deleting", Danger: true,
				Run: func(ctx context.Context, s *cloud.Session, r Resource) error {
					c, err := s.Image(ctx)
					if err != nil {
						return err
					}
					return images.Delete(ctx, c, r.ID).ExtractErr()
				}},
		},
	})
}

func volumeRes(v volumes.Volume, servers map[string]string) Resource {
	var att []string
	for _, a := range v.Attachments {
		name := servers[a.ServerID]
		if name == "" {
			name = Short(a.ServerID)
		}
		att = append(att, name+":"+a.Device)
	}
	status := v.Status
	if slices.Contains(transitionalStates, v.Status) && !v.UpdatedAt.IsZero() {
		status += " (" + Age(v.UpdatedAt) + ")" // how long it has been in this state
	}
	return Resource{
		Kind:      KindVolume,
		ID:        v.ID,
		Name:      v.Name,
		Status:    v.Status,
		ProjectID: v.TenantID,
		Created:   v.CreatedAt,
		Cells: []string{v.Name, v.ID, status, fmt.Sprintf("%dG", v.Size), v.VolumeType, v.Bootable,
			strings.Join(att, ", "), v.AvailabilityZone, Age(v.CreatedAt)},
		Info: fmt.Sprintf("%s  %dG %s", status, v.Size, v.VolumeType),
		Raw:  v,
	}
}

func snapshotsWhere(ctx context.Context, s *cloud.Session, opts snapshots.ListOpts) ([]Resource, error) {
	c, err := s.BlockStorage(ctx)
	if err != nil {
		return nil, err
	}
	opts.TenantID = projectFilter(s) // no-op for project-scoped tokens, see serversWhere
	pages, err := snapshots.List(c, opts).AllPages(ctx)
	if err != nil {
		return nil, err
	}
	all, err := snapshots.ExtractSnapshots(pages)
	if err != nil {
		return nil, err
	}
	out := make([]Resource, 0, len(all))
	for _, sn := range all {
		out = append(out, snapshotRes(sn))
	}
	return out, nil
}

func snapshotRes(sn snapshots.Snapshot) Resource {
	return Resource{
		Kind:      KindSnapshot,
		ID:        sn.ID,
		Name:      sn.Name,
		Status:    sn.Status,
		ProjectID: sn.ProjectID,
		Created:   sn.CreatedAt,
		Cells:     []string{sn.Name, sn.ID, sn.Status, fmt.Sprintf("%dG", sn.Size), sn.VolumeID, Age(sn.CreatedAt)},
		Info:      fmt.Sprintf("%s  %dG", sn.Status, sn.Size),
		Raw:       sn,
	}
}

func imageRes(img images.Image) Resource {
	return Resource{
		Kind:      KindImage,
		ID:        img.ID,
		Name:      img.Name,
		Status:    string(img.Status),
		ProjectID: img.Owner,
		Created:   img.CreatedAt,
		Cells: []string{img.Name, img.ID, string(img.Status), string(img.Visibility), img.DiskFormat,
			bytesHuman(img.SizeBytes), fmt.Sprintf("%dG", img.MinDiskGigabytes), Age(img.CreatedAt)},
		Info: fmt.Sprintf("%s  %s  %s", img.Status, img.Visibility, bytesHuman(img.SizeBytes)),
		Raw:  img,
	}
}

func imageNames(ctx context.Context, s *cloud.Session) (map[string]string, error) {
	return memo(ctx, s, "image-names", 5*time.Minute, func(ctx context.Context) (map[string]string, error) {
		c, err := s.Image(ctx)
		if err != nil {
			return nil, err
		}
		pages, err := images.List(c, images.ListOpts{Limit: 1000}).AllPages(ctx)
		if err != nil {
			return nil, err
		}
		return namesFrom(pages, images.ExtractImages, func(img images.Image) (string, string) { return img.ID, img.Name })
	})
}
