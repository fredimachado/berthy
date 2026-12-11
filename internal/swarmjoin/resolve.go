package swarmjoin

// NodeResolveMatch describes one Swarm node or cluster registration matched by `kedgr agent node-resolve`.
type NodeResolveMatch struct {
	NodeID       string `json:"node_id"`
	Role         string `json:"role,omitempty"`
	Agent        bool   `json:"agent,omitempty"`
	State        string `json:"state,omitempty"`
	Availability string `json:"availability,omitempty"`
	InSwarm      bool   `json:"in_swarm"`
	Registered   bool   `json:"registered"`
}

// NodeResolveReply is the JSON answer of `kedgr agent node-resolve`.
type NodeResolveReply struct {
	Matches   []NodeResolveMatch `json:"matches"`
	Ambiguous bool               `json:"ambiguous,omitempty"`
}
