package state

import (
	"fmt"
	"maps"
	"slices"
	"time"

	"kedgr/internal/manifest"
)

// AppliedRolePlacement summarizes one role's (or the managed connector's) placement and uptime contract from its
// stored release manifest.
type AppliedRolePlacement struct {
	Role        string            `json:"role"`
	HasData     bool              `json:"has_data,omitempty"`
	Server      string            `json:"server,omitempty"`
	Labels      map[string]string `json:"labels,omitempty"`
	EveryServer bool              `json:"every_server,omitempty"`
	Uptime      time.Duration     `json:"uptime,omitempty"`
}

// AppliedPlacement summarizes one currently applied app's data and placement, as read from its stored release.
type AppliedPlacement struct {
	App         string                 `json:"app"`
	Kind        string                 `json:"kind,omitempty"`
	HasData     bool                   `json:"has_data"`
	Pinned      bool                   `json:"pinned"`
	Servers     []string               `json:"servers,omitempty"`
	DataServers []string               `json:"data_servers,omitempty"`
	Roles       []AppliedRolePlacement `json:"roles,omitempty"`
}

// AppliedPlacementsReply is the JSON output of `kedgr agent applied-placements`.
type AppliedPlacementsReply struct {
	Apps     []AppliedPlacement `json:"apps"`
	Retained []RetainedData     `json:"retained,omitempty"`
}

func labelsToMap(l manifest.Labels) map[string]string {
	pairs := l.Pairs()
	if len(pairs) == 0 {
		return nil
	}
	out := make(map[string]string, len(pairs))
	for _, p := range pairs {
		out[p.Key] = p.Value
	}
	return out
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
	res.Kind = a.Kind
	servers := map[string]struct{}{}
	dataServers := map[string]struct{}{}
	recordServer := func(w manifest.Where, data bool) {
		if on, ok := w.(manifest.OnServer); ok && on.Server != "" {
			servers[on.Server] = struct{}{}
			if data {
				dataServers[on.Server] = struct{}{}
			}
		}
	}
	switch a.Kind {
	case "compose":
		res.HasData = true
		w := m.RoleWhere(app, "")
		recordServer(w, true)
		_, res.Pinned = w.(manifest.OnServer)
	case "image":
		if a.Placement != nil {
			recordServer(m.RoleWhere(app, ""), false)
		}
		unpinnedData := false
		for _, role := range slices.Sorted(maps.Keys(a.Roles)) {
			r := a.Roles[role]
			w := m.RoleWhere(app, role)
			roleData := len(m.RoleVolumes(app, role)) > 0
			recordServer(w, roleData)
			if roleData {
				res.HasData = true
				if _, ok := w.(manifest.OnServer); !ok {
					unpinnedData = true
				}
			}
			rp := AppliedRolePlacement{Role: role, HasData: roleData}
			if u, err := r.Health.UptimeThreshold(); err == nil {
				rp.Uptime = u
			}
			switch w := w.(type) {
			case manifest.OnServer:
				rp.Server = w.Server
			case manifest.OnLabels:
				rp.Labels = labelsToMap(w.Labels)
			case manifest.EveryServer:
				rp.EveryServer = true
				rp.Labels = labelsToMap(w.Labels)
			}
			res.Roles = append(res.Roles, rp)
		}
		if res.HasData {
			res.Pinned = !unpinnedData
		}
	}
	if len(servers) > 0 {
		res.Servers = slices.Sorted(maps.Keys(servers))
	}
	if len(dataServers) > 0 {
		res.DataServers = slices.Sorted(maps.Keys(dataServers))
	}
	return res, nil
}
