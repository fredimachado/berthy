package cli

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"syscall"

	"kedgr/internal/agent"
	"kedgr/internal/node"
	"kedgr/internal/swarmjoin"
)

const swarmJoinKeyPath = "/run/kedgr/join.key"

var swarmJoinUsage = map[string]string{
	"join-key":          "usage: kedgr agent join-key",
	"join-token":        "usage: kedgr agent join-token <worker|manager>",
	"swarm-join":        "usage: kedgr agent swarm-join ADVERTISE MANAGER_ADDRESS",
	"join-token-rotate": "usage: kedgr agent join-token-rotate <worker|manager>",
	"swarm-leave":       "usage: kedgr agent swarm-leave",
}

type swarmJoinHelper struct {
	keyPath string
	docker  *swarmjoin.Client
}

var newSwarmJoinHelper = localSwarmJoinHelper

func swarmJoinArgs(name string, args []string) bool {
	switch name {
	case "join-key", "swarm-leave":
		return len(args) == 0
	case "join-token", "join-token-rotate":
		return len(args) == 1 && (args[0] == "worker" || args[0] == "manager")
	case "swarm-join":
		if len(args) != 2 {
			return false
		}
		for _, arg := range args {
			address, err := netip.ParseAddr(arg)
			if err != nil || address.Zone() != "" || address.Unmap().IsUnspecified() {
				return false
			}
		}
		return true
	}
	return false
}

func runSwarmJoinCommand(name string, args []string, stdin io.Reader, out, errout io.Writer) (code int) {
	if !swarmJoinArgs(name, args) {
		fmt.Fprintln(errout, swarmJoinUsage[name])
		return 2
	}
	h, ok := newSwarmJoinHelper(name, errout)
	if !ok {
		return 1
	}
	ctx, stop := commandContextFor(os.Interrupt, syscall.SIGTERM)
	defer finishInterrupt(ctx, stop, &code)
	var answer []byte
	var err error
	switch name {
	case "join-key":
		answer, err = swarmjoin.JoinKey(h.keyPath)
	case "join-token":
		answer, err = h.docker.JoinToken(ctx, args[0], stdin)
	case "swarm-join":
		err = h.docker.Join(ctx, h.keyPath, args[0], args[1], stdin)
	case "join-token-rotate":
		err = h.docker.Rotate(ctx, args[0])
	case "swarm-leave":
		err = h.docker.Leave(ctx)
	}
	if err != nil {
		fmt.Fprintln(errout, name+":", err)
		return 1
	}
	if len(answer) != 0 {
		if _, err := out.Write(answer); err != nil {
			fmt.Fprintln(errout, name+": cannot write answer")
			return 1
		}
	}
	return 0
}

func localSwarmJoinHelper(name string, errout io.Writer) (swarmJoinHelper, bool) {
	if runtime.GOOS != "linux" {
		fmt.Fprintln(errout, name, "runs on the server")
		return swarmJoinHelper{}, false
	}
	socket := node.DefaultDockerSocket
	if name == "join-token" || name == "join-token-rotate" {
		if asAgentUser(name, errout) != 0 {
			return swarmJoinHelper{}, false
		}
		f, err := agent.LoadFile("/etc/kedgr/agent.json")
		if err == nil {
			err = f.ValidateResolved(agent.ResolveLocal)
		}
		if err != nil {
			fmt.Fprintln(errout, name+": cannot load the installed agent configuration")
			return swarmJoinHelper{}, false
		}
		if f.DockerSocket != "" {
			socket = f.DockerSocket
		}
	} else if os.Geteuid() != 0 {
		fmt.Fprintln(errout, name+": must run as root")
		return swarmJoinHelper{}, false
	}
	if name == "join-key" {
		if err := os.MkdirAll(filepath.Dir(swarmJoinKeyPath), 0700); err != nil {
			fmt.Fprintln(errout, "join-key: cannot create the private key directory")
			return swarmJoinHelper{}, false
		}
	}
	docker := swarmjoin.New(func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	})
	return swarmJoinHelper{keyPath: swarmJoinKeyPath, docker: docker}, true
}
