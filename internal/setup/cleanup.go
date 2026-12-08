package setup

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strconv"

	"kedgr/internal/agentclient"
	"kedgr/internal/scope"
)

// The records PendingCleanup reports.
const (
	CleanupDecommission = "decommission" // a decommission record: DecommissionSteps resume from it
	CleanupRemoval      = "removal"      // a removal record: MovedRemovalSteps resume from it
	CleanupNone         = "none"
)

// PendingCleanup reads, without changing anything, which cleanup record the server holds for the session's environment
// (plan-39 slice 9 step 2, placed in slice 7). Both records at once is refused: no cleanup writes the second while the
// first is pending.
func PendingCleanup(ctx context.Context, s *Session) (string, error) {
	id := scope.ID{Project: s.Opts.Project, Environment: s.Opts.Env}
	if !scope.ValidProject(id.Project) || !scope.ValidEnvironment(id.Environment) || id.CheckLength() != nil {
		return "", errors.New("cleanup requires a valid project and environment")
	}
	script := "# read cleanup records\nset -eu\n" + removalStat +
		"for file in " + shellQuote(decommissionRecordPath(id)) + " " + shellQuote(removalRecordPath(id)) + "; do\n" + `  stat_entry "$file"
  case "$entry" in
    absent) printf 'absent\n';;
    *" 0 600 1 regular file") printf 'present\n';;
    *) exit 1;;
  esac
done
`
	res, err := s.R.Run(ctx, script, nil)
	var transport *SSHTransportError
	if errors.As(err, &transport) {
		return "", err
	}
	if err != nil || res.Code != 0 || len(res.Stderr) != 0 {
		return "", errors.New("could not read the cleanup records")
	}
	switch string(res.Stdout) {
	case "absent\nabsent\n":
		return CleanupNone, nil
	case "present\nabsent\n":
		return CleanupDecommission, nil
	case "absent\npresent\n":
		return CleanupRemoval, nil
	case "present\npresent\n":
		return "", fmt.Errorf("the server holds both %s and %s: keep both and finish the cleanup by hand", decommissionRecordPath(id), removalRecordPath(id))
	}
	return "", errors.New("could not read the cleanup records")
}

// CleanupCopy is what kedgr migrate --cleanup reads of the old server before it changes anything (plan-39 slice 9 step 3).
type CleanupCopy struct {
	TargetCopy
	Listen string // the agent's listen address from agent.json; "" when the server has no agent.json
}

// cleanupConfigScript says whether agent.json is there. loadRemovalConfig then checks the file and its staging paths.
const cleanupConfigScript = "# inspect cleanup configuration\nset -eu\n" + removalStat + "stat_entry " + configPath + "\n" +
	"if [ \"$entry\" = absent ]; then printf 'absent\\n'; else printf 'present\\n'; fi\n"

// ProbeCleanup reads, without changing anything, what the server holds of the session's environment: loadRemovalConfig
// when agent.json is there, then ProbeTarget, which then reads agent.json's environments instead of running setup's full
// probe (plan-39 slice 9 step 3).
func ProbeCleanup(ctx context.Context, s *Session) (CleanupCopy, error) {
	res, err := s.R.Run(ctx, cleanupConfigScript, nil)
	var transport *SSHTransportError
	if errors.As(err, &transport) {
		return CleanupCopy{}, err
	}
	answered := err == nil && res.Code == 0 && len(res.Stderr) == 0
	present := answered && string(res.Stdout) == "present\n"
	if !present && (!answered || string(res.Stdout) != "absent\n") {
		return CleanupCopy{}, errors.New("could not read whether the server has an agent configuration")
	}
	if present {
		if _, err := loadRemovalConfig(ctx, s); err != nil {
			return CleanupCopy{}, err
		}
	} else {
		s.F = &Facts{}
	}
	t, err := ProbeTarget(ctx, s)
	if err != nil {
		return CleanupCopy{}, err
	}
	c := CleanupCopy{TargetCopy: t}
	if s.existing != nil {
		c.Listen = s.existing.Listen
	}
	return c, nil
}

// The refusals of CheckCleanupEntry (plan-39 N39-7, R5-7, n3). Fixed guidance, no generated command.
var (
	ErrEntryNamesThisServer = errors.New("the local CLI configuration still points at this server: finish the move with kedgr migrate first")
	ErrEntryNamesHost       = errors.New("the local CLI configuration names its agent by host name, which cleanup cannot compare with this server: set the entry's URL to the agent's IP address first")
	errEntryURL             = errors.New("the local CLI configuration's URL for this environment is not a valid agent URL")
)

// CheckCleanupEntry refuses a cleanup while the local CLI entry for the session's environment names this server's agent,
// which listens at listen (agent.json). The entry's URL is normalised: its host must be an IP literal, its port is 80 when
// absent, and its path is ignored, so a prefixed URL still matches. No local configuration, or no entry, passes.
func CheckCleanupEntry(opts Options, listen string) error {
	ip, port, err := ParseListen(listen)
	serverIP, ok := netip.AddrFromSlice(ip)
	if err != nil || !ok {
		// ParseListen's text names --listen; this address comes from agent.json.
		return errors.New("could not read the server's listen address")
	}
	server := netip.AddrPortFrom(serverIP.Unmap(), uint16(port))
	path, err := agentclient.ConfigPath(opts.CLIConfig)
	if err != nil {
		// No location is known, so there is no local entry to compare, as in the removal's cli_config step.
		return nil
	}
	c, err := ReadCLIConfig(path)
	if err != nil {
		return err
	}
	entry, ok := c.Projects[opts.Project].Environments[opts.Env]
	if !ok {
		return nil
	}
	u, err := agentclient.ParseAgentURL(entry.URL)
	if err != nil {
		return errEntryURL
	}
	addr, err := netip.ParseAddr(u.Hostname())
	if err != nil {
		return ErrEntryNamesHost
	}
	entryPort := uint64(80)
	if p := u.Port(); p != "" {
		if entryPort, err = strconv.ParseUint(p, 10, 16); err != nil {
			return errEntryURL
		}
	}
	if netip.AddrPortFrom(addr.Unmap().WithZone(""), uint16(entryPort)) == server {
		return ErrEntryNamesThisServer
	}
	return nil
}
