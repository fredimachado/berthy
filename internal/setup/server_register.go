package setup

import (
	"context"
	"errors"
	"net/netip"
	"strings"

	"kedgr/internal/state"
)

// RegisterServer registers the server nodeID at address in the agent's cluster store, which gives it a new node token, and
// returns that token's digest for the server's node.json. A server already registered gets a new token. The agent is
// stopped for the write and started again, as for a cluster credential. The digest belongs in node.json only: a caller
// never puts it in a step detail.
func RegisterServer(ctx context.Context, r Runner, nodeID string, address netip.AddrPort) (string, error) {
	if !state.ValidNodeID(nodeID) || !state.ValidServerAddress(address) {
		return "", errors.New("the server needs a Swarm node ID and a private ADDRESS:PORT")
	}
	script, err := clusterWriterCommand(ctx, r, "# register server", "server registration requires an installed and running kedgr.service",
		binPath+" agent server-register "+nodeID+" "+shellQuote(address.String())+" </dev/null 2>/dev/null")
	if err != nil {
		return "", err
	}
	res, err := r.Run(ctx, script, nil)
	if err != nil {
		return "", errors.New("could not confirm the server registration or service startup")
	}
	switch res.Code {
	case 0:
		if digest, ok := digestLine(res.Stdout); ok {
			return digest, nil
		}
		return "", errors.New("the server was registered, but its token digest could not be read")
	case 21:
		return "", errors.New("could not stop kedgr.service; the server was not registered")
	case 22:
		return "", errors.New("the server was not registered; kedgr.service is running")
	case 23:
		return "", errors.New("the server was registered, but kedgr.service did not come up")
	case 24:
		return "", errors.New("the server was not registered and kedgr.service did not come up")
	case 25:
		return "", errors.New("kedgr.service stopped before the server could be registered")
	default:
		return "", errors.New("could not confirm the server registration or service startup")
	}
}

// UnregisterServer removes nodeID from the agent's cluster store, stopping and restarting kedgr.service once through
// the RegisterServer maintenance script family.
func UnregisterServer(ctx context.Context, r Runner, nodeID string) error {
	if !state.ValidNodeID(nodeID) {
		return errors.New("the server needs a Swarm node ID")
	}
	script, err := clusterWriterCommand(ctx, r, "# unregister server", "server removal requires an installed and running kedgr.service",
		binPath+" agent server-unregister "+nodeID+" </dev/null >/dev/null 2>&1")
	if err != nil {
		return err
	}
	res, err := r.Run(ctx, script, nil)
	if err != nil {
		return errors.New("could not confirm the server removal or service startup")
	}
	switch res.Code {
	case 0:
		return nil
	case 21:
		return errors.New("could not stop kedgr.service; the server was not unregistered")
	case 22:
		return errors.New("the server was not unregistered; kedgr.service is running")
	case 23:
		return errors.New("the server was unregistered, but kedgr.service did not come up")
	case 24:
		return errors.New("the server was not unregistered and kedgr.service did not come up")
	case 25:
		return errors.New("kedgr.service stopped before the server could be unregistered")
	default:
		return errors.New("could not confirm the server removal or service startup")
	}
}

// digestLine reads the one line kedgr agent server-register prints: sha256: and 64 lowercase hex digits.
func digestLine(out []byte) (string, bool) {
	digest, ok := strings.CutPrefix(string(out), "sha256:")
	if !ok {
		return "", false
	}
	digest, ok = strings.CutSuffix(digest, "\n")
	if !ok || len(digest) != 64 || strings.Trim(digest, "0123456789abcdef") != "" {
		return "", false
	}
	return digest, true
}
