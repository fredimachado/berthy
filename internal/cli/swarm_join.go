package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"kedgr/internal/agent"
	"kedgr/internal/node"
	"kedgr/internal/nodeproto"
	"kedgr/internal/swarmjoin"
)

const swarmJoinKeyPath = "/run/kedgr/join.key"

var swarmJoinUsage = map[string]string{
	"join-key":          "usage: kedgr agent join-key",
	"join-token":        "usage: kedgr agent join-token <worker|manager>",
	"swarm-join":        "usage: kedgr agent swarm-join ADVERTISE MANAGER_ADDRESS",
	"join-token-rotate": "usage: kedgr agent join-token-rotate <worker|manager>",
	"swarm-leave":       "usage: kedgr agent swarm-leave",
	"node-label":        "usage: kedgr agent node-label",
	"reach":             "usage: kedgr agent reach ADDRESS:PORT",
	"host-mtu":          "usage: kedgr agent host-mtu ADDRESS",
	"node-protocol":     "usage: kedgr agent node-protocol",
}

type swarmJoinHelper struct {
	keyPath string
	docker  *swarmjoin.Client
}

var newSwarmJoinHelper = localSwarmJoinHelper

func swarmJoinArgs(name string, args []string) bool {
	switch name {
	case "join-key", "swarm-leave", "node-label", "node-protocol":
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
	case "reach":
		if len(args) != 1 {
			return false
		}
		ap, err := netip.ParseAddrPort(args[0])
		return err == nil && ap.Addr().Zone() == "" && !ap.Addr().Unmap().IsUnspecified() && ap.Port() != 0
	case "host-mtu":
		if len(args) != 1 {
			return false
		}
		address, err := netip.ParseAddr(args[0])
		return err == nil && address.Zone() == "" && !address.Unmap().IsUnspecified()
	}
	return false
}

func runSwarmJoinCommand(name string, args []string, stdin io.Reader, out, errout io.Writer) (code int) {
	if !swarmJoinArgs(name, args) {
		fmt.Fprintln(errout, swarmJoinUsage[name])
		return 2
	}
	if name == "reach" {
		return runAgentReach(args[0], errout)
	}
	if name == "host-mtu" {
		return runAgentHostMTU(args[0], out, errout)
	}
	if name == "node-protocol" {
		if _, err := io.WriteString(out, strconv.Itoa(nodeproto.Protocol)+"\n"); err != nil {
			fmt.Fprintln(errout, "node-protocol: cannot write answer")
			return 1
		}
		return 0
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
	case "node-label":
		var req swarmjoin.LabelRequest
		req, err = swarmjoin.ParseLabelRequest(stdin)
		if err == nil {
			var res swarmjoin.LabelResult
			res, err = h.docker.LabelNode(ctx, req)
			if err == nil {
				answer, err = json.Marshal(res)
				if err == nil {
					answer = append(answer, '\n')
				}
			}
		}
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
	} else if name == "node-label" {
		if f, err := agent.LoadFile("/etc/kedgr/agent.json"); err == nil && f.ValidateResolved(agent.ResolveLocal) == nil && f.DockerSocket != "" {
			socket = f.DockerSocket
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			// Ignore unreadable agent.json only when absent on a fresh server.
			fmt.Fprintln(errout, name+": cannot load the installed agent configuration")
			return swarmJoinHelper{}, false
		}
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

const reachTimeout = 3 * time.Second

func runAgentReach(target string, errout io.Writer) (code int) {
	ctx, stop := commandContextFor(os.Interrupt, syscall.SIGTERM)
	defer finishInterrupt(ctx, stop, &code)
	conn, err := (&net.Dialer{Timeout: reachTimeout}).DialContext(ctx, "tcp", target)
	if err != nil {
		fmt.Fprintln(errout, "reach: not reachable")
		return 1
	}
	_ = conn.Close() //nolint:errcheck // The completed TCP dial determines reachability; close releases the socket.
	return 0
}

func runAgentHostMTU(addrStr string, out, errout io.Writer) int {
	want, err := netip.ParseAddr(addrStr)
	if err != nil {
		fmt.Fprintln(errout, swarmJoinUsage["host-mtu"])
		return 2
	}
	want = want.Unmap()
	mtu, ok := interfaceMTUForAddr(want)
	if !ok {
		fmt.Fprintln(errout, "host-mtu: could not read interface MTU")
		return 1
	}
	if _, err := io.WriteString(out, strconv.Itoa(mtu)+"\n"); err != nil {
		fmt.Fprintln(errout, "host-mtu: cannot write answer")
		return 1
	}
	return 0
}

func interfaceMTUForAddr(want netip.Addr) (int, bool) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return 0, false
	}
	for _, iface := range ifaces {
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			parsed, ok := netip.AddrFromSlice(ip)
			if ok && parsed.Unmap() == want && iface.MTU > 0 {
				return iface.MTU, true
			}
		}
	}
	return 0, false
}
