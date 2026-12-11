package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/netip"
	"os"
	"regexp"
	"syscall"

	"kedgr/internal/agent"
	"kedgr/internal/engine"
	"kedgr/internal/swarmjoin"
)

const nodeResolveUsage = "usage: kedgr agent node-resolve NAME [ADDRESS]"

var nodeResolveName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

func parseNodeResolveArgs(args []string) (name string, addr netip.Addr, hasAddr, ok bool) {
	if len(args) != 1 && len(args) != 2 {
		return "", netip.Addr{}, false, false
	}
	if !nodeResolveName.MatchString(args[0]) {
		return "", netip.Addr{}, false, false
	}
	if len(args) == 2 {
		parsed, err := netip.ParseAddr(args[1])
		if err != nil || parsed.Zone() != "" || parsed.Unmap().IsUnspecified() {
			return "", netip.Addr{}, false, false
		}
		return args[0], parsed.Unmap(), true, true
	}
	return args[0], netip.Addr{}, false, true
}

func runNodeResolve(args []string, out, errout io.Writer) (code int) {
	name, addr, hasAddr, ok := parseNodeResolveArgs(args)
	if !ok {
		fmt.Fprintln(errout, nodeResolveUsage)
		return 2
	}
	if code := asAgentUser("node-resolve", errout); code != 0 {
		return code
	}
	f, err := agent.LoadFile("/etc/kedgr/agent.json")
	if err == nil {
		err = f.ValidateResolved(agent.ResolveLocal)
	}
	if err != nil {
		fmt.Fprintln(errout, "node-resolve: cannot load the installed agent configuration")
		return 1
	}
	serverName, err := f.ServerName()
	if err != nil {
		fmt.Fprintln(errout, "node-resolve: cannot read the agent's server name")
		return 1
	}
	ctx, stop := commandContextFor(os.Interrupt, syscall.SIGTERM)
	defer finishInterrupt(ctx, stop, &code)
	remotes, err := agent.ReadServers(ctx, f.Cluster)
	defer func() {
		for _, r := range remotes {
			clear(r.Token)
		}
	}()
	if err != nil {
		fmt.Fprintln(errout, "node-resolve: cannot read registered servers")
		return 1
	}
	eng := engine.New(f.DockerSocket, serverName, nil)
	agentHost, err := eng.Hosts().Host(ctx, serverName)
	if err != nil {
		fmt.Fprintln(errout, "node-resolve: cannot reach the agent's Docker daemon")
		return 1
	}
	agentNodeID, err := agentHost.NodeID(ctx)
	if err != nil || agentNodeID == "" {
		fmt.Fprintln(errout, "node-resolve: cannot read the agent's Swarm node")
		return 1
	}
	nodes, err := eng.Cluster().Nodes(ctx)
	if err != nil {
		fmt.Fprintln(errout, "node-resolve: cannot list Swarm nodes")
		return 1
	}
	reply := resolveNodeForLeave(name, addr, hasAddr, agentNodeID, serverName, nodes, remotes)
	if err := json.NewEncoder(out).Encode(reply); err != nil {
		fmt.Fprintln(errout, "node-resolve: cannot write answer")
		return 1
	}
	return 0
}

// resolveNodeForLeave resolves name through engine.ServerNames (the same resolver server-op uses)
// and correlates with the cluster registration store by node ID and, when provided, advertise address.
func resolveNodeForLeave(name string, addr netip.Addr, hasAddr bool, agentNodeID, agentServer string, nodes []engine.Node, remotes []engine.Remote) swarmjoin.NodeResolveReply {
	names := engine.ServerNames(agentNodeID, agentServer, nodes)
	regSet := make(map[string]bool, len(remotes))
	for _, r := range remotes {
		regSet[r.NodeID] = true
	}
	nodeByID := make(map[string]engine.Node, len(nodes))
	for _, n := range nodes {
		nodeByID[n.ID] = n
	}

	reply := swarmjoin.NodeResolveReply{Matches: []swarmjoin.NodeResolveMatch{}}
	seen := map[string]int{}
	addSwarmNode := func(n engine.Node) {
		if idx, ok := seen[n.ID]; ok {
			if regSet[n.ID] {
				reply.Matches[idx].Registered = true
			}
			return
		}
		seen[n.ID] = len(reply.Matches)
		reply.Matches = append(reply.Matches, swarmjoin.NodeResolveMatch{
			NodeID:       n.ID,
			Role:         n.Role,
			Agent:        n.ID == agentNodeID,
			State:        n.State,
			Availability: n.Availability,
			InSwarm:      true,
			Registered:   regSet[n.ID],
		})
	}

	var matched bool
	for _, n := range nodes {
		if names[n.ID] == name {
			addSwarmNode(n)
			matched = true
			break
		}
	}
	if !matched {
		// Detect name collisions where engine.ServerNames fell back to ID prefixes because multiple nodes wanted name.
		var claimants []engine.Node
		for _, n := range nodes {
			label := n.Labels["kedgr.server"]
			if label == name || (label == "" && n.Hostname == name) {
				claimants = append(claimants, n)
			}
		}
		if len(claimants) > 1 {
			reply.Ambiguous = true
			for _, n := range claimants {
				addSwarmNode(n)
			}
		}
	}

	if hasAddr {
		for _, r := range remotes {
			if r.Address.Addr().Unmap() != addr.Unmap() {
				continue
			}
			if idx, ok := seen[r.NodeID]; ok {
				reply.Matches[idx].Registered = true
				continue
			}
			if n, ok := nodeByID[r.NodeID]; ok {
				addSwarmNode(n)
				continue
			}
			seen[r.NodeID] = len(reply.Matches)
			reply.Matches = append(reply.Matches, swarmjoin.NodeResolveMatch{
				NodeID:     r.NodeID,
				InSwarm:    false,
				Registered: true,
			})
		}
	}

	if len(reply.Matches) > 1 {
		reply.Ambiguous = true
	}
	return reply
}
