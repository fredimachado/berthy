package engine

import (
	"context"
	"regexp"
)

// Node is one Swarm node of the agent's cluster, as the manager lists it.
type Node struct {
	ID, Hostname, Role, Availability, State, Addr string
	Labels                                        map[string]string
}

// node is a node in the manager's /nodes list. The role is the node's spec, the one Swarm is asked to keep: a manager being
// demoted still reports a manager status for a while.
type node struct {
	ID          string
	Description struct{ Hostname string }
	Spec        struct {
		Role, Availability string
		Labels             map[string]string
	}
	Status struct{ State, Addr string }
}

// Nodes lists the cluster's nodes.
func (e *manager) Nodes(ctx context.Context) ([]Node, error) {
	var ns []node
	if err := e.get(ctx, "/nodes", &ns); err != nil {
		return nil, err
	}
	out := make([]Node, 0, len(ns))
	for _, n := range ns {
		out = append(out, Node{ID: n.ID, Hostname: n.Description.Hostname, Role: n.Spec.Role, Availability: n.Spec.Availability, State: n.Status.State, Addr: n.Status.Addr, Labels: n.Spec.Labels})
	}
	return out, nil
}

// serverLabel is the node label that names a node's server, and serverLabelValue the names it accepts: manifest
// identifiers, as manifest's identifier pattern defines them.
const serverLabel = "kedgr.server"

var (
	serverLabelValue = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	nodeHostname     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,252}$`)
)

// wantedName is a node's preferred name: its kedgr.server label when that is a manifest identifier, else its hostname when
// that is a valid DNS name, else "".
func wantedName(n Node) string {
	if label := n.Labels[serverLabel]; serverLabelValue.MatchString(label) {
		return label
	}
	if nodeHostname.MatchString(n.Hostname) {
		return n.Hostname
	}
	return ""
}

// ServerNames gives every node a unique server name: the agent node always gets agentName. Any other node whose wanted name
// is empty, equals agentName, or equals another node's wanted name, the agent node's included, is named by the first 12
// characters of its ID (the full ID if even that collides). A node whose full ID collides too gets no name, so it routes
// nowhere: ServerOf answers *UnknownNodeError for it.
func ServerNames(agentNodeID, agentName string, nodes []Node) map[string]string {
	// Every node's wanted name counts, the agent node's too: a name two nodes want belongs to neither, even when one of them
	// is the agent's node, which is named agentName whatever it wants.
	wanted := map[string]int{}
	for _, n := range nodes {
		wanted[wantedName(n)]++
	}
	names := map[string]string{agentNodeID: agentName}
	taken := map[string]bool{agentName: true}
	var unnamed []Node
	for _, n := range nodes {
		if n.ID == agentNodeID {
			continue
		}
		if w := wantedName(n); w != "" && w != agentName && wanted[w] == 1 {
			names[n.ID], taken[w] = w, true
			continue
		}
		unnamed = append(unnamed, n)
	}
	prefixes := map[string]int{}
	for _, n := range unnamed {
		prefixes[idPrefix(n.ID)]++
	}
	// Each fallback is checked against every reserved and assigned name, and against the other fallbacks, so the order of
	// the list never decides a name.
	fallback, uses := map[string]string{}, map[string]int{}
	for _, n := range unnamed {
		name := idPrefix(n.ID)
		if taken[name] || prefixes[name] > 1 {
			name = n.ID
		}
		fallback[n.ID] = name
		uses[name]++
	}
	for id, name := range fallback {
		if !taken[name] && uses[name] == 1 {
			names[id] = name
		}
	}
	return names
}

// idPrefix is the first 12 characters of a node ID, the length Docker shows.
func idPrefix(id string) string { return id[:min(len(id), 12)] }
