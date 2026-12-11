package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
)

// Node is one Swarm node of the agent's cluster, as the manager lists it.
type Node struct {
	ID, Hostname, Role, Availability, State, Addr string
	ManagerReachability                           string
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
	Status        struct{ State, Addr string }
	ManagerStatus *struct{ Reachability string }
}

// Nodes lists the cluster's nodes.
func (e *manager) Nodes(ctx context.Context) ([]Node, error) {
	var ns []node
	if err := e.get(ctx, "/nodes", &ns); err != nil {
		return nil, err
	}
	out := make([]Node, 0, len(ns))
	for _, n := range ns {
		reach := ""
		if n.ManagerStatus != nil {
			reach = n.ManagerStatus.Reachability
		}
		out = append(out, Node{ID: n.ID, Hostname: n.Description.Hostname, Role: n.Spec.Role, Availability: n.Spec.Availability, State: n.Status.State, Addr: n.Status.Addr, ManagerReachability: reach, Labels: n.Spec.Labels})
	}
	return out, nil
}

// ErrNodeVersionConflict means Swarm refused a node update whose version is no longer the node's.
var ErrNodeVersionConflict = errors.New("node update out of sequence")

// NodeSnapshot is a node as the manager stores it: the version an update names, and the spec an update sends back whole.
type NodeSnapshot struct {
	ID      string
	Version uint64
	Spec    json.RawMessage
}

// OwnNode reads the node of the manager's own daemon, which is the agent's server.
func (e *manager) OwnNode(ctx context.Context) (NodeSnapshot, error) {
	id, err := (&daemon{client: e.client}).NodeID(ctx)
	if err != nil {
		return NodeSnapshot{}, err
	}
	return e.InspectNode(ctx, id)
}

// InspectNode reads a Swarm node's version and full spec by node ID.
func (e *manager) InspectNode(ctx context.Context, id string) (NodeSnapshot, error) {
	p, err := pathID(id)
	if err != nil {
		return NodeSnapshot{}, err
	}
	var x struct {
		ID      string
		Version struct{ Index uint64 }
		Spec    json.RawMessage
	}
	if err := e.jsonRequest(ctx, "GET", "/nodes/"+p, nil, nil, &x); err != nil {
		return NodeSnapshot{}, err
	}
	if x.ID != id || !validSpec(x.Spec) {
		return NodeSnapshot{}, fmt.Errorf("invalid Docker response")
	}
	return NodeSnapshot{ID: x.ID, Version: x.Version.Index, Spec: x.Spec}, nil
}

// RemoveNode removes a down or left Swarm node without forcing.
func (e *manager) RemoveNode(ctx context.Context, id string) error {
	p, err := pathID(id)
	if err != nil {
		return err
	}
	return e.jsonRequestAt(ctx, dockerAPI, "DELETE", "/nodes/"+p, nil, nil, nil, serviceMutationDeadline)
}

// SetNodeAvailability returns a copy of a Swarm node spec JSON with its Availability field set to availability,
// preserving every other spec member.
func SetNodeAvailability(spec json.RawMessage, availability string) (json.RawMessage, error) {
	if availability != "active" && availability != "drain" && availability != "pause" {
		return nil, fmt.Errorf("invalid node availability")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(spec, &fields); err != nil || fields == nil {
		return nil, fmt.Errorf("invalid node spec")
	}
	raw, err := json.Marshal(availability)
	if err != nil {
		return nil, err
	}
	fields["Availability"] = raw
	return json.Marshal(fields)
}

// UpdateNode replaces the node's spec at version. A version that is no longer the node's is ErrNodeVersionConflict.
func (e *manager) UpdateNode(ctx context.Context, id string, version uint64, spec json.RawMessage) error {
	p, err := pathID(id)
	if err != nil {
		return err
	}
	if !validSpec(spec) {
		return fmt.Errorf("invalid node spec")
	}
	resp, deadline, err := e.sendRequest(ctx, dockerAPI, "POST", "/nodes/"+p+"/update?version="+strconv.FormatUint(version, 10), spec, nil, serviceMutationDeadline)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return updateAnswer(resp, deadline, ErrNodeVersionConflict)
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
