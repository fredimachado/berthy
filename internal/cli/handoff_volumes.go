package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"syscall"

	"kedgr/internal/engine"
	"kedgr/internal/setup"
	"kedgr/internal/state"
)

// handoffVolumesCommand is the helper kedgr migrate runs as root on the new server before it parks: SOCKET NAME... answers
// one JSON line, setup.EncodeHeldVolumes. It runs as root because the agent user's helpers run without the docker group.
const handoffVolumesCommand = setup.HandoffVolumesCommand

// volumeLabeler is what the helper needs of Docker: engine.Host's VolumeLabels, a GET that answers found=false on 404.
type volumeLabeler interface {
	VolumeLabels(ctx context.Context, name string) (map[string]string, bool, error)
}

func runHandoffVolumes(args []string, out, errout io.Writer) (code int) {
	if len(args) < 2 || !serverPath(args[0]) || !validVolumeNames(args[1:]) {
		fmt.Fprintln(errout, handoffVolumesCommand+": expected an absolute clean socket path and one or more volume names")
		return 2
	}
	if runtime.GOOS != "linux" {
		fmt.Fprintln(errout, handoffVolumesCommand, "runs on the server")
		return 1
	}
	ctx, stop := commandContextFor(os.Interrupt, syscall.SIGTERM)
	defer finishInterrupt(ctx, stop, &code)
	// Only the server's own Docker: no remotes, and the agent's server is answered without a network call.
	hosts := engine.New(args[0], "", nil).Hosts()
	docker, err := hosts.Host(ctx, hosts.AgentServer())
	if err != nil {
		fmt.Fprintln(errout, handoffVolumesCommand+": could not read the volumes")
		return 1
	}
	return printHeldVolumes(ctx, docker, args[1:], out, errout)
}

// validVolumeNames reports whether names are Docker volume names, none repeated.
func validVolumeNames(names []string) bool {
	for i, n := range names {
		if !setup.ValidKeptVolume(n) || slices.Contains(names[:i], n) {
			return false
		}
	}
	return true
}

// printHeldVolumes asks Docker for each name in order and prints the answer once, whole: a failed read prints nothing, so a
// partial answer can never read as a complete one. A label that is not a move attempt is sent as "", so nothing of a
// foreign volume leaves the server.
func printHeldVolumes(ctx context.Context, docker volumeLabeler, names []string, out, errout io.Writer) int {
	vs := make([]setup.HeldVolume, 0, len(names))
	for _, n := range names {
		labels, found, err := docker.VolumeLabels(ctx, n)
		if err != nil {
			fmt.Fprintln(errout, handoffVolumesCommand+": could not read the volumes")
			return 1
		}
		v := setup.HeldVolume{Name: n, Held: found}
		if a := labels[state.HandoffVolumeLabel]; found && setup.ValidMoveAttempt(a) {
			v.Attempt = a
		}
		vs = append(vs, v)
	}
	line, err := setup.EncodeHeldVolumes(vs)
	if err != nil {
		fmt.Fprintln(errout, handoffVolumesCommand+": could not read the volumes")
		return 1
	}
	if _, err := out.Write(line); err != nil {
		fmt.Fprintln(errout, handoffVolumesCommand+": cannot write answer")
		return 1
	}
	return 0
}
