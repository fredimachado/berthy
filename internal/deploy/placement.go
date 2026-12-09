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
			if err := c.composeDataStays(ctx, pc, app, m.RoleWhere(app, "")); err != nil {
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
				for _, v := range m.RoleVolumes(app, role) {
					if err := pc.volumeStays(ctx, app, m.VolumeName(c.Environment, v), m.RoleWhere(app, role)); err != nil {
						return err
					}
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
	if _, err := pc.hosts.Host(ctx, server); err != nil {
		return serverRefusal(err)
	}
	return nil
}

// placementRefusal reports whether r is a refusal of the placement check, which a failed deploy shows.
func placementRefusal(r Refusal) bool {
	s := string(r)
	return r == errPlacementCheck || placementMessage.MatchString(s) || dataMessage.MatchString(s) || serverMessage.MatchString(s)
}

// dataMessage is the text of a refusal that keeps an app's data on the server that holds it (S35-12), or that will not
// use a volume a server's node cannot show to be Kedgr's. APP, SERVER, FROM and TO are manifest identifiers and VOLUME a
// scoped Docker volume name, each checked before it goes into the text.
var dataMessage = regexp.MustCompile(`^app [a-z0-9][a-z0-9_-]{0,62}( keeps its data on server [a-z0-9][a-z0-9_-]{0,62}; moving it to [a-z0-9][a-z0-9_-]{0,62} is not supported\. Back up its volumes, remove the app with its volumes, then deploy it on [a-z0-9][a-z0-9_-]{0,62} and restore|: volume [a-z0-9][a-z0-9_.-]{0,254} on server [a-z0-9][a-z0-9_-]{0,62} was not created by Kedgr and may hold (this app's data; Kedgr will not place the app on [a-z0-9][a-z0-9_-]{0,62}|data; Kedgr will not mount it)\. Give the app's volume a new name in the manifest and copy the data into it by hand; see "Copy an unlabelled volume into a Kedgr volume" in the user guide)$`)

var volumeName = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,254}$`)

// unlabelledHint is what an unlabelled-volume refusal tells the operator to do.
const unlabelledHint = `. Give the app's volume a new name in the manifest and copy the data into it by hand; see "Copy an unlabelled volume into a Kedgr volume" in the user guide`

func refuseMove(app, from, to string) error {
	if !placementName.MatchString(from) || !placementName.MatchString(to) {
		return errPlacementCheck
	}
	return Refusal("app " + app + " keeps its data on server " + from + "; moving it to " + to + " is not supported. Back up its volumes, remove the app with its volumes, then deploy it on " + to + " and restore")
}

// volumeStays refuses a role whose volume, by its Docker name, is on another server than the one its placement names, in
// a cluster of several nodes. Every server is asked, because absence needs a complete answer: a server that cannot answer
// refuses with its ServerError text. A server's node refuses an unlabelled volume with its scope fault. On the proposed
// server that volume is never mounted; on another one it may be this role's data from before placement, so the deploy is
// refused and the volume is never treated as absent.
func (pc placementView) volumeStays(ctx context.Context, app, name string, where manifest.Where) error {
	to, pinned := where.(manifest.OnServer)
	if !pinned || len(pc.nodes) < 2 {
		return nil
	}
	if !volumeName.MatchString(name) || !placementName.MatchString(to.Server) {
		return errPlacementCheck
	}
	servers := slices.Sorted(slices.Values(pc.servers))
	for _, s := range servers {
		if !placementName.MatchString(s) {
			return errPlacementCheck
		}
		h, err := pc.hosts.Host(ctx, s)
		if err != nil {
			return serverRefusal(err)
		}
		v, ok := h.(interface {
			VolumeExists(context.Context, string) (bool, error)
		})
		if !ok {
			return errPlacementCheck
		}
		exists, err := v.VolumeExists(ctx, name)
		var status *engine.StatusError
		switch {
		case errors.As(err, &status) && status.NotKedgrs && s == to.Server:
			return Refusal("app " + app + ": volume " + name + " on server " + s + " was not created by Kedgr and may hold data; Kedgr will not mount it" + unlabelledHint)
		case errors.As(err, &status) && status.NotKedgrs:
			return Refusal("app " + app + ": volume " + name + " on server " + s + " was not created by Kedgr and may hold this app's data; Kedgr will not place the app on " + to.Server + unlabelledHint)
		case err != nil:
			return serverRefusal(err)
		case exists && s != to.Server:
			return refuseMove(app, s, to.Server)
		}
	}
	return nil
}

// composeDataStays refuses a Compose app placed on another server than the one its applied release ran on, in a cluster
// of several nodes. A release that named no server ran on the agent's server, where Compose ran before placement. An app
// with no applied release has no data yet.
func (c *Controller) composeDataStays(ctx context.Context, pc placementView, app string, where manifest.Where) error {
	to, pinned := where.(manifest.OnServer)
	if !pinned || len(pc.nodes) < 2 {
		return nil
	}
	applied, isCompose, err := c.appliedCompose(ctx, app)
	if err != nil {
		return placementFailure{err}
	}
	if !isCompose {
		return nil
	}
	from := pc.hosts.AgentServer()
	if s, ok := applied.RoleWhere(app, "").(manifest.OnServer); ok {
		from = s.Server
	}
	if from != to.Server {
		return refuseMove(app, from, to.Server)
	}
	return nil
}

// serverRefusal is the ServerError text of a server that cannot answer, or the fixed placement failure for any other error.
func serverRefusal(err error) error {
	var fault *engine.ServerError
	if errors.As(err, &fault) && serverMessage.MatchString(fault.Error()) {
		return Refusal(fault.Error())
	}
	return placementFailure{err}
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
