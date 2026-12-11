package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"

	"kedgr/internal/swarmjoin"
)

// helperBin returns the staged candidate binary when this run staged one, else the installed binary.
func (s *Session) helperBin() string {
	if s.staged.Binary {
		return binPath + ".new"
	}
	return binPath
}

// LabelStep applies kedgr.server=<name> and servers.<name>.labels on the agent's Swarm node through the node-label
// helper. It runs after binary so the candidate binary is staged on fresh and upgraded servers, and before install
// steps so a cross-environment naming refusal stops setup before changing state or configuration.
func LabelStep() Step { return Step{"label", labelStep} }

func labelStep(ctx context.Context, s *Session) (string, string, error) {
	if s.Opts.Server == "" {
		return StatusSkipped, "no manifest server name", nil
	}
	ip := s.Opts.ListenIP
	if ip == nil {
		ip = s.Opts.DefaultListenIP
	}
	if ip == nil {
		return "", "", errors.New("could not determine the server address for node labeling")
	}
	addr := ip.String()
	f, err := s.facts(ctx)
	if err != nil {
		return "", "", err
	}
	desired := swarmjoin.FormatLabels(s.Opts.Server, s.Opts.Labels)
	if s.DryRun && (s.freshDocker || s.dockerStopped || f.SwarmState != "active" || !s.binary.installed) {
		s.Log.Would(binPath + " agent node-label")
		return StatusWouldChange, "would set " + strings.Join(desired, " "), nil
	}
	req := swarmjoin.LabelRequest{
		Server:  s.Opts.Server,
		Address: addr,
		Labels:  s.Opts.Labels,
		DryRun:  s.DryRun,
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return "", "", errors.New("could not encode the node label request")
	}
	payload = append(payload, '\n')
	script := shellQuote(s.helperBin()) + " agent node-label"
	res, err := s.R.Run(ctx, script, bytes.NewReader(payload))
	if err != nil {
		return "", "", fmt.Errorf("labeling the Swarm node: %w", err)
	}
	if res.Code != 0 {
		msg := strings.TrimPrefix(failureText(res), "node-label: ")
		if msg == "" {
			msg = "could not label the Swarm node"
		}
		return "", "", errors.New(msg)
	}
	var out swarmjoin.LabelResult
	if err := json.Unmarshal(bytes.TrimSpace(res.Stdout), &out); err != nil || len(out.Labels) == 0 {
		return "", "", errors.New("could not read the node label result")
	}
	detail := strings.Join(out.Labels, " ")
	if out.Changed {
		if s.DryRun {
			return StatusWouldChange, "would set " + detail, nil
		}
		return StatusChanged, detail, nil
	}
	return StatusOK, detail, nil
}

// nodeCheckStep checks a server other than the agent's: Linux, systemd, supported arch, its manifest address assigned
// on the box, and binary source availability.
func nodeCheckStep(ctx context.Context, s *Session) (string, string, error) {
	f, err := s.facts(ctx)
	if err != nil {
		return "", "", err
	}
	if f.OS != "Linux" {
		return "", "", fmt.Errorf("this server runs %s, not Linux", orUnknown(clean(f.OS)))
	}
	if !f.Systemd {
		return "", "", errors.New("systemd is not running on this server")
	}
	arch := goArch(f.Arch)
	if arch == "" {
		return "", "", fmt.Errorf("unsupported CPU architecture %s: Kedgr supports x86_64 and aarch64", orUnknown(clean(f.Arch)))
	}
	ip := s.Opts.DefaultListenIP
	if ip == nil {
		ip = s.Opts.ListenIP
	}
	if ip == nil {
		return "", "", errors.New("this server has no address in the manifest")
	}
	assigned := false
	for _, a := range f.Addrs {
		if parsed := net.ParseIP(a); parsed != nil && parsed.Equal(ip) {
			assigned = true
		}
	}
	if !assigned {
		return "", "", fmt.Errorf("%s is not assigned to this server: the manifest's address for it must be one of its addresses", ip)
	}
	s.binary, s.binaryErr = s.prepareBinary(ctx, f, arch)
	if s.binaryErr != nil && !s.DryRun {
		return "", "", s.binaryErr
	}
	if err := checkAgentProtocol(ctx, s); err != nil {
		return "", "", err
	}
	if err := checkNodeServersAccess(ctx, s); err != nil {
		return "", "", err
	}
	return StatusOK, fmt.Sprintf("linux %s, systemd, %s assigned", arch, ip), nil
}
