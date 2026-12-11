package state

import (
	"fmt"
	"maps"
	"slices"

	"kedgr/internal/manifest"
)

// AppliedPlacement summarizes one currently applied app's data and placement, as read from its stored release.
type AppliedPlacement struct {
	App     string   `json:"app"`
	HasData bool     `json:"has_data"`
	Pinned  bool     `json:"pinned"`
	Servers []string `json:"servers,omitempty"`
}

// AppliedPlacementsReply is the JSON output of `kedgr agent applied-placements`.
type AppliedPlacementsReply struct {
	Apps []AppliedPlacement `json:"apps"`
}

// summarizeAppliedPlacement resolves an applied app's data and placement from its stored release manifest.
// Every Compose app holds data on its server; an image app holds data when any role mounts a volume.
// Pinned is true when every data-bearing app or role resolves to manifest.OnServer (Anywhere and OnLabels are not pinned).
func summarizeAppliedPlacement(app string, raw []byte) (AppliedPlacement, error) {
	m, err := manifest.DecodeRelease(raw, app == manifest.ConnectorAppName)
	if err != nil {
		return AppliedPlacement{}, fmt.Errorf("decode release manifest for %s: %w", app, err)
	}
	res := AppliedPlacement{App: app}
	a, ok := m.Apps[app]
	if !ok {
		return res, nil
	}
	servers := map[string]struct{}{}
	recordServer := func(w manifest.Where) {
		if on, ok := w.(manifest.OnServer); ok && on.Server != "" {
			servers[on.Server] = struct{}{}
		}
	}
	switch a.Kind {
	case "compose":
		res.HasData = true
		w := m.RoleWhere(app, "")
		recordServer(w)
		_, res.Pinned = w.(manifest.OnServer)
	case "image":
		if a.Placement != nil {
			recordServer(m.RoleWhere(app, ""))
		}
		unpinnedData := false
		for _, role := range slices.Sorted(maps.Keys(a.Roles)) {
			w := m.RoleWhere(app, role)
			recordServer(w)
			if len(m.RoleVolumes(app, role)) > 0 {
				res.HasData = true
				if _, ok := w.(manifest.OnServer); !ok {
					unpinnedData = true
				}
			}
		}
		if res.HasData {
			res.Pinned = !unpinnedData
		}
	}
	if len(servers) > 0 {
		res.Servers = slices.Sorted(maps.Keys(servers))
	}
	return res, nil
}
