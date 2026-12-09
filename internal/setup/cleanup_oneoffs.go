package setup

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"kedgr/internal/scope"
	"kedgr/internal/strictjson"
)

// oneOffContainer is the portion of a Docker inspection used to decide what to remove.
type oneOffContainer struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Status      string `json:"status"`
	Project     string `json:"project"`
	Environment string `json:"environment"`
	OneOff      string `json:"oneoff"`
}

// Docker renders an absent label as JSON null.
const oneOffInspect = `{"id":{{json .Id}},"name":{{json .Name}},"status":{{json .State.Status}},` +
	`"project":{{json (index .Config.Labels "kedgr.project")}},"environment":{{json (index .Config.Labels "kedgr.environment")}},` +
	`"oneoff":{{json (index .Config.Labels "kedgr.oneoff")}}}`

var errReadOneOffs = errors.New("could not read this environment's one-off containers: nothing was removed")

// OneOffContainersStep removes a moved environment's stopped one-offs. The caller
// runs it after checking the finished move and resolving the token used to redact its report.
func OneOffContainersStep() Step { return Step{Name: "containers", Run: removeOneOffs} }

func removeOneOffs(ctx context.Context, s *Session) (string, string, error) {
	id := scope.ID{Project: s.Opts.Project, Environment: s.Opts.Env}
	if s.existing == nil {
		return "", "", errors.New("could not read the agent configuration")
	}
	socket := s.existing.DockerSocket
	if socket == "" {
		socket = dockerSocket
	}
	ready, err := removalDockerReady(ctx, s.R, socket)
	if err != nil {
		return "", "", err
	}
	if !ready {
		return "", "", errors.New("could not verify that Docker is running, so cleanup could not check this environment's one-off containers: nothing was removed")
	}
	docker := dockerCLI(socket, 30)
	seen, err := listOneOffs(ctx, s, docker)
	if err != nil {
		return "", "", err
	}
	remove, kept := sortOneOffs(id, seen)
	keptDetail := ""
	if len(kept) > 0 {
		keptDetail = fmt.Sprintf("; kept %d %s that %s not stopped: %s", len(kept),
			plural(len(kept), "one-off container", "one-off containers"), plural(len(kept), "is", "are"), oneOffNames(kept))
	}
	if len(remove) == 0 {
		return StatusOK, "no stopped one-off containers of " + id.String() + keptDetail, nil
	}
	if s.DryRun {
		return StatusWouldChange, oneOffRemovalDetail("would remove", id, remove) + keptDetail, nil
	}

	var input strings.Builder
	for _, c := range remove {
		input.WriteString(c.ID + "\n")
	}
	input.WriteString("end\n")
	script := `# remove one-off containers
set -eu
input=$(cat)
[ "$(printf '%s\n' "$input" | tail -n 1)" = end ] || exit 3
ids=$(printf '%s\n' "$input" | sed '$d')
[ -n "$ids" ] || exit 3
if printf '%s\n' "$ids" | grep -Evxq '[0-9a-f]{64}'; then exit 3; else [ "$?" -eq 1 ] || exit 3; fi
` + "printf '%s\\n' \"$ids\" | xargs -r -n 100 " + dockerCLI(socket, 120) + "container rm >/dev/null 2>&1\n"
	// rm without -f refuses running containers. The re-list establishes what was removed even if rm failed.
	_, err = s.R.Run(ctx, script, strings.NewReader(input.String()))
	var transport *SSHTransportError
	if errors.As(err, &transport) {
		return "", "", err
	}
	after, err := listOneOffs(ctx, s, docker)
	if err != nil {
		return "", "", fmt.Errorf("could not confirm which one-off containers of %s were removed: run kedgr migrate --cleanup again", id.String())
	}
	present := make(map[string]bool, len(after))
	for _, c := range after {
		present[c.ID] = true
	}
	var removed, remaining []oneOffContainer
	for _, c := range remove {
		if present[c.ID] {
			remaining = append(remaining, c)
		} else {
			removed = append(removed, c)
		}
	}
	if len(remaining) == 0 {
		return StatusChanged, oneOffRemovalDetail("removed", id, removed) + keptDetail, nil
	}
	detail := oneOffRemovalDetail("could not remove", id, remaining)
	if len(removed) > 0 {
		detail = fmt.Sprintf("%s; could not remove %d: %s", oneOffRemovalDetail("removed", id, removed), len(remaining), oneOffNames(remaining))
	}
	return "", "", errors.New(detail + keptDetail + ": run kedgr migrate --cleanup again")
}

func oneOffNames(containers []oneOffContainer) string {
	names := make([]string, len(containers))
	for i, c := range containers {
		names[i] = strings.TrimPrefix(c.Name, "/")
	}
	return strings.Join(names, ", ")
}

func oneOffRemovalDetail(action string, id scope.ID, containers []oneOffContainer) string {
	n := len(containers)
	return fmt.Sprintf("%s %d stopped %s of %s: %s", action, n,
		plural(n, "one-off container", "one-off containers"), id.String(), oneOffNames(containers))
}

func listOneOffs(ctx context.Context, s *Session, docker string) ([]oneOffContainer, error) {
	script := "# list one-off containers\nset -eu\nids=$(" + docker + "container ls -aq --no-trunc --filter " +
		shellQuote("label="+scope.LabelProject+"="+s.Opts.Project) + " --filter " +
		shellQuote("label="+scope.LabelEnvironment+"="+s.Opts.Env) + " --filter label=kedgr.oneoff)\n" + `
n=$(printf '%s\n' "$ids" | grep -c . || :)
printf '%s\n' "$n"
[ "$n" -ne 0 ] || exit 0
printf '%s\n' "$ids"
printf '%s\n' "$ids" | xargs -r -n 100 ` + docker + "container inspect --format " + shellQuote(oneOffInspect) + "\n"
	res, err := s.R.Run(ctx, script, nil)
	var transport *SSHTransportError
	if errors.As(err, &transport) {
		return nil, err
	}
	if err != nil || res.Code != 0 || len(res.Stderr) > 0 {
		return nil, errReadOneOffs
	}
	return parseOneOffs(string(res.Stdout))
}

func parseOneOffs(out string) ([]oneOffContainer, error) {
	body, hasNewline := strings.CutSuffix(out, "\n")
	if !hasNewline || len(out) >= maxCaptured {
		return nil, errReadOneOffs
	}
	lines := strings.Split(body, "\n")
	n, err := strconv.Atoi(lines[0])
	if err != nil || len(lines)%2 != 1 || n != len(lines)/2 {
		return nil, errReadOneOffs
	}
	want := make(map[string]bool, n)
	for _, id := range lines[1 : n+1] {
		if !validHexID(id) || want[id] {
			return nil, errReadOneOffs
		}
		want[id] = true
	}
	var seen []oneOffContainer
	for _, line := range lines[n+1:] {
		c, ok := decodeOneOff(line)
		if !ok || !want[c.ID] {
			return nil, errReadOneOffs
		}
		delete(want, c.ID)
		seen = append(seen, c)
	}
	return seen, nil
}

func decodeOneOff(line string) (oneOffContainer, bool) {
	// A map distinguishes explicit null labels from missing members.
	var fields map[string]*string
	if err := strictjson.Unmarshal([]byte(line), &fields); err != nil || len(fields) != 6 {
		return oneOffContainer{}, false
	}
	id, name, status := fields["id"], fields["name"], fields["status"]
	project, hasProject := fields["project"]
	env, hasEnv := fields["environment"]
	oneOff, hasOneOff := fields["oneoff"]
	if id == nil || name == nil || status == nil || !hasProject || !hasEnv || !hasOneOff {
		return oneOffContainer{}, false
	}
	if !strings.HasPrefix(*name, "/") || !dockerObjectName.MatchString((*name)[1:]) {
		return oneOffContainer{}, false
	}
	label := func(value *string) string {
		if value == nil {
			return ""
		}
		return *value
	}
	return oneOffContainer{ID: *id, Name: *name, Status: *status, Project: label(project), Environment: label(env), OneOff: label(oneOff)}, true
}

func sortOneOffs(id scope.ID, seen []oneOffContainer) (remove, notStopped []oneOffContainer) {
	for _, c := range seen {
		if c.Project != id.Project || c.Environment != id.Environment || c.OneOff == "" {
			continue
		}
		switch c.Status {
		case "exited", "created", "dead":
			remove = append(remove, c)
		default:
			notStopped = append(notStopped, c)
		}
	}
	return remove, notStopped
}
