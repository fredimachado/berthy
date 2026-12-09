package deploy

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"sort"

	"kedgr/internal/engine"
	"kedgr/internal/manifest"
)

// nodeLister is the Swarm manager's node list, which the placement check reads. engine.Cluster has it.
type nodeLister interface {
	Nodes(ctx context.Context) ([]engine.Node, error)
}

var _ nodeLister = engine.Cluster(nil)

// errPlacementCheck is a placement check that could not read the cluster or name what it found.
const errPlacementCheck Refusal = "placement check failed"

// placementFailure is errPlacementCheck with its cause, which only the logs and diagnostics read.
type placementFailure struct{ cause error }

func (e placementFailure) Error() string   { return string(errPlacementCheck) }
func (e placementFailure) Unwrap() []error { return []error{errPlacementCheck, e.cause} }

// placementMessage is the text of a placement refusal. APP, ROLE and SERVER are manifest identifiers, checked before they
// go into the text.
var placementMessage = regexp.MustCompile(`^app [a-z0-9][a-z0-9_-]{0,62}(: server [a-z0-9][a-z0-9_-]{0,62} (has not joined the cluster|has no kedgr\.server label; set it up with kedgr setup)| role [a-z0-9][a-z0-9_-]{0,62}: no ready, active server matches its placement| has data and must name its server in a cluster of several servers)$`)

var placementName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// placementView is what the placement check reads, once per check: the cluster's nodes, and the servers the Hosts name.
type placementView struct {
	nodes   []engine.Node
	servers []string
	hosts   Hosts
}

// checkPlacement refuses a deploy of apps whose placement the cluster cannot meet, before the deploy changes anything. It
// reads the cluster's nodes once and the servers once. A node is eligible when it is ready and active. With two or more
// nodes, data must name its server: a Compose app, or an image role that mounts a volume, placed anywhere or by labels is
// refused. A role placed on a server needs that server to have joined and to carry its kedgr.server label; a role placed
// by labels needs an eligible node with every label; each eligible node a placement names must have a usable Host. A
// Compose app needs only its server and its Host: Swarm does not place it. Every refusal is a Refusal whose text
// PublicMessage accepts.
func (c *Controller) checkPlacement(ctx context.Context, m manifest.Manifest, apps []string) error {
	hs := c.hosts()
	if hs == nil {
		// Without Docker the deploy fails at its first host work, as Docker unavailable.
		return nil
	}
	// This fallback exists only for test engines: engine.Cluster lists its nodes. An engine without the list is read as a
	// cluster of one node, the agent's server, labelled as LabelOwnNode labels it.
	nodes := []engine.Node{{Hostname: hs.AgentServer(), State: "ready", Availability: "active", Labels: map[string]string{"kedgr.server": hs.AgentServer()}}}
	if lister, ok := c.engine().(nodeLister); ok {
		var err error
		if nodes, err = lister.Nodes(ctx); err != nil {
			return placementFailure{err}
		}
	}
	servers, err := hs.Servers(ctx)
	if err != nil {
		return placementFailure{err}
	}
	pc := placementView{nodes: nodes, servers: servers, hosts: hs}
	for _, app := range apps {
		a, ok := m.Apps[app]
		if !ok {
			continue
		}
		if !placementName.MatchString(app) {
			return errPlacementCheck
		}
		switch a.Kind {
		case "compose":
			if err := pc.check(ctx, app, "", m.RoleWhere(app, ""), true); err != nil {
				return err
			}
		case "image":
			roles := make([]string, 0, len(a.Roles))
			for role := range a.Roles {
				roles = append(roles, role)
			}
			sort.Strings(roles)
			for _, role := range roles {
				if !placementName.MatchString(role) {
					return errPlacementCheck
				}
				if err := pc.check(ctx, app, role, m.RoleWhere(app, role), len(m.RoleVolumes(app, role)) > 0); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// check refuses one role's placement, or a Compose app's when role is "". data says the role keeps data.
func (pc placementView) check(ctx context.Context, app, role string, where manifest.Where, data bool) error {
	server, pinned := where.(manifest.OnServer)
	if data && !pinned && len(pc.nodes) >= 2 {
		return Refusal("app " + app + " has data and must name its server in a cluster of several servers")
	}
	var matching []engine.Node
	switch w := where.(type) {
	case manifest.OnServer:
		if !placementName.MatchString(w.Server) {
			return errPlacementCheck
		}
		if !slices.Contains(pc.servers, w.Server) {
			return Refusal("app " + app + ": server " + w.Server + " has not joined the cluster")
		}
		for _, n := range pc.nodes {
			if n.Labels["kedgr.server"] == w.Server {
				matching = append(matching, n)
			}
		}
		if len(matching) == 0 {
			return Refusal("app " + app + ": server " + w.Server + " has no kedgr.server label; set it up with kedgr setup")
		}
	case manifest.OnLabels:
		for _, n := range pc.nodes {
			if hasLabels(n, w.Labels) {
				matching = append(matching, n)
			}
		}
	default:
		matching = pc.nodes
	}
	if role == "" {
		// Compose runs on its server's Host, not as Swarm tasks.
		if pinned {
			return pc.usable(ctx, server.Server)
		}
		return nil
	}
	var eligible []engine.Node
	for _, n := range matching {
		if n.State == "ready" && n.Availability == "active" {
			eligible = append(eligible, n)
		}
	}
	if len(eligible) == 0 {
		return Refusal("app " + app + " role " + role + ": no ready, active server matches its placement")
	}
	switch where.(type) {
	case manifest.OnServer:
		return pc.usable(ctx, server.Server)
	case manifest.OnLabels:
		for _, n := range eligible {
			name, err := pc.hosts.ServerOf(ctx, n.ID)
			if err != nil {
				return placementFailure{err}
			}
			if err := pc.usable(ctx, name); err != nil {
				return err
			}
		}
	}
	return nil
}

// usable refuses a server whose Host cannot be used, with the ServerError text.
func (pc placementView) usable(ctx context.Context, server string) error {
	_, err := pc.hosts.Host(ctx, server)
	if err == nil {
		return nil
	}
	var fault *engine.ServerError
	if errors.As(err, &fault) && serverMessage.MatchString(fault.Error()) {
		return Refusal(fault.Error())
	}
	return placementFailure{err}
}

// placementRefusal reports whether r is a refusal of the placement check, which a failed deploy shows.
func placementRefusal(r Refusal) bool {
	return r == errPlacementCheck || placementMessage.MatchString(string(r)) || serverMessage.MatchString(string(r))
}

// hasLabels reports whether the node has every label.
func hasLabels(n engine.Node, labels manifest.Labels) bool {
	for _, p := range labels.Pairs() {
		if v, ok := n.Labels[p.Key]; !ok || v != p.Value {
			return false
		}
	}
	return true
}
