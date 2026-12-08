package engine

import "context"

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
