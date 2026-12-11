package deploy

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"kedgr/internal/engine"
	"kedgr/internal/logctx"
)

// Compose writes a container's config-hash label from its service with the references resolved: a volumes_from entry
// becomes a bare container ID or name (svc[:mode] the ID of svc's first container, container:X[:mode] the name X; the
// mode is dropped), and service:svc in network_mode, ipc or pid becomes container:<ID> (Compose v5.5.1
// resolveServiceReferences, the same in v2.39.4). `compose config --hash` hashes the unresolved service, so its value
// never matches such a container. composeRefHashes asks Compose for the resolved hash instead, through an override file
// that writes the references in their resolved form. Compose v2.39.4's `config --hash` hashes the unresolved env_file
// form, while its up hashes the environment read from the file, so there a service with references and an env_file
// never matches and plans recreate, as before #322.

// referencedServices returns the services of the project that svc references: each volumes_from entry without
// container: (its :mode dropped), and service: in network_mode, ipc or pid.
func referencedServices(svc composeConfigService) []string {
	var out []string
	for _, ref := range svc.VolumesFrom {
		if _, ok := sharedContainer(ref); !ok {
			name, _, _ := strings.Cut(ref, ":")
			out = append(out, name)
		}
	}
	for _, mode := range []string{svc.NetworkMode, svc.Ipc, svc.Pid} {
		if name, ok := strings.CutPrefix(mode, "service:"); ok {
			out = append(out, name)
		}
	}
	return out
}

// resolvedHash reports whether Compose hashes svc with its references resolved: it has a volumes_from entry (container:
// included, whose prefix Compose drops) or service: in network_mode, ipc or pid.
func resolvedHash(svc composeConfigService) bool {
	return len(svc.VolumesFrom) > 0 || len(referencedServices(svc)) > 0
}

// composeRefsOverride returns a Compose override file that writes the references of each service Compose hashes resolved
// (resolvedHash) in their resolved form, and the names of those services, sorted. A service reference resolves to the
// ID of the referenced service's container whose canonical name sorts first, among its non-one-off containers in any
// state, as Compose picks it. A service that references a service with no container is left out: the plan's cascade
// recreates it. A bare volumes_from target that is not a service of the project gets a placeholder service, without
// which Compose refuses the reference; `config --hash` hashes only the services it is asked for.
func composeRefsOverride(cfg composeConfigFile, containers []engine.ComposeContainer) ([]byte, []string) {
	first := map[string]engine.ComposeContainer{}
	for _, ctr := range containers {
		if have, ok := first[ctr.Service]; !ctr.OneOff && (!ok || ctr.Name < have.Name) {
			first[ctr.Service] = ctr
		}
	}
	var services strings.Builder
	var names []string
	placeholders := map[string]bool{}
	for _, name := range sortedKeys(cfg.Services) {
		svc := cfg.Services[name]
		if !resolvedHash(svc) {
			continue
		}
		var lines strings.Builder
		resolved := true
		// resolve is the container ID a service reference stands for in the hash.
		resolve := func(service string) string {
			ctr, ok := first[service]
			resolved = resolved && ok
			return ctr.ID
		}
		var targets, quoted []string
		for _, ref := range svc.VolumesFrom {
			target, ok := sharedContainer(ref)
			if !ok {
				service, _, _ := strings.Cut(ref, ":")
				target = resolve(service)
			}
			targets = append(targets, target)
			quoted = append(quoted, strconv.Quote(target))
		}
		if len(quoted) > 0 {
			lines.WriteString("    volumes_from: !override [" + strings.Join(quoted, ", ") + "]\n")
		}
		for _, mode := range []struct{ key, value string }{{"network_mode", svc.NetworkMode}, {"ipc", svc.Ipc}, {"pid", svc.Pid}} {
			if service, ok := strings.CutPrefix(mode.value, "service:"); ok {
				lines.WriteString("    " + mode.key + ": " + strconv.Quote("container:"+resolve(service)) + "\n")
			}
		}
		if !resolved {
			continue
		}
		for _, target := range targets {
			if _, ok := cfg.Services[target]; !ok {
				placeholders[target] = true
			}
		}
		names = append(names, name)
		services.WriteString("  " + strconv.Quote(name) + ":\n" + lines.String())
	}
	if len(names) == 0 {
		return nil, nil
	}
	for _, target := range sortedKeys(placeholders) {
		services.WriteString("  " + strconv.Quote(target) + ":\n    image: \"kedgr-placeholder\"\n")
	}
	return []byte("services:\n" + services.String()), names
}

// composeRefHashes returns, by service, the hash Compose writes for each service composeRefsOverride covers, read with
// one `compose config --hash` run over the staged files and the override. It returns nil when no service needs it, and
// when the run fails or its output is not exactly one valid hash for each of those services. A service with references
// that has no hash here is unresolved, and the plan recreates its existing containers rather than keep them on a guess.
//
// A fault of site, the app's server, is returned as site.fault classifies it: the plan is refused with the server's text,
// never planned as a recreate.
func (c *Controller) composeRefHashes(ctx context.Context, site composeSite, project, dir string, files []string, cfg composeConfigFile, containers []engine.ComposeContainer) (map[string]string, error) {
	override, names := composeRefsOverride(cfg, containers)
	if len(names) == 0 {
		return nil, nil
	}
	hashes, err := c.readRefHashes(ctx, site, project, dir, files, override, names)
	if f := site.fault(err); f != nil {
		return nil, f
	}
	if err != nil {
		logctx.From(ctx, c.Log).WarnContext(ctx, "compose reference hashes unavailable; existing services with references plan recreate")
		return nil, nil
	}
	return hashes, nil
}

// errRefHashes is reference hashes readRefHashes could not read for a reason other than the run's error.
var errRefHashes = errors.New("compose reference hashes unavailable")

// readRefHashes writes override into a private temporary directory, which it removes after the run, and reads the
// hashes of names with it, after files.
func (c *Controller) readRefHashes(ctx context.Context, site composeHost, project, dir string, files []string, override []byte, names []string) (map[string]string, error) {
	tmp, err := c.newComposeDir(".refs-")
	if err != nil {
		return nil, errRefHashes
	}
	defer c.cleanupCompose(ctx, tmp)
	file := filepath.Join(tmp, "refs.yaml")
	if os.WriteFile(file, override, 0600) != nil {
		return nil, errRefHashes
	}
	out, _, err := site.RunCompose(ctx, engine.ComposeRun{Project: project, Dir: dir, Files: append(slices.Clone(files), file), Command: engine.ComposeHash{Services: names}})
	if err != nil {
		return nil, err
	}
	hashes, err := composeHashes(out)
	if err != nil || len(hashes) != len(names) {
		return nil, errRefHashes
	}
	for _, name := range names {
		if !composeConfigHash.MatchString(hashes[name]) {
			return nil, errRefHashes
		}
	}
	return hashes, nil
}

// composeConfigHash matches the config hash Compose computes (ServiceHash, the same in v2.39.4 and v5.5.1): a SHA-256 digest
// as 64 lowercase hex digits. readRefHashes takes nothing else as an answer, whatever the container's label holds.
var composeConfigHash = regexp.MustCompile(`^[0-9a-f]{64}$`)
