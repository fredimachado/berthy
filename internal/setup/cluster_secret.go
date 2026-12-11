package setup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"

	"kedgr/internal/api"
	"kedgr/internal/keywrap"
)

// ClusterSecretEnd terminates the private writer's input. A credential cannot contain NUL.
const ClusterSecretEnd = keywrap.SecretEnd

// PreviewClusterSecret checks the server and records the maintenance command without sending it.
func (s *Session) PreviewClusterSecret(ctx context.Context, name string) error {
	script, err := clusterSecretCommand(ctx, s.R, name)
	if err == nil {
		s.Log.Would(script)
	}
	return err
}

// SetClusterSecret sends one credential to the installed writer and verifies that the service starts again.
func SetClusterSecret(ctx context.Context, r Runner, name string, value []byte) error {
	if len(value) == 0 || len(value) > api.MaxSecretValue || bytes.ContainsAny(value, "\r\n\x00") {
		return errors.New("the cluster credential must be a nonempty single line")
	}
	script, err := clusterSecretCommand(ctx, r, name)
	if err != nil {
		return err
	}
	res, err := r.Run(ctx, script, io.MultiReader(bytes.NewReader(value), strings.NewReader(ClusterSecretEnd)))
	if err != nil {
		return errors.New("could not confirm the cluster credential write or service startup")
	}
	// The exit status is the only output used from the command that reads the credential.
	switch res.Code {
	case 0:
		return nil
	case 21:
		return errors.New("could not stop kedgr.service; the credential was not stored")
	case 22:
		return errors.New("the cluster credential was not stored; kedgr.service is running")
	case 23:
		return errors.New("the cluster credential was stored, but kedgr.service did not come up")
	case 24:
		return errors.New("the cluster credential was not stored and kedgr.service did not come up")
	case 25:
		return errors.New("kedgr.service stopped before the cluster credential could be written")
	default:
		return errors.New("could not confirm the cluster credential write or service startup")
	}
}

func clusterSecretCommand(ctx context.Context, r Runner, name string) (string, error) {
	if err := api.CheckSecretName(name); err != nil {
		return "", err
	}
	return clusterWriterCommand(ctx, r, "# store cluster credential", "cluster credentials require an installed and running kedgr.service",
		binPath+" agent setup-cluster-secret "+shellQuote(name)+" >/dev/null 2>&1")
}

// agentWithGroups runs a maintenance writer as the agent user while keeping its supplementary groups (such as docker).
const agentWithGroups = "setpriv --reuid=kedgr --regid=kedgr --init-groups "

// clusterWriterCommand checks that kedgr.service is installed and running with a cluster store, and returns the script
// that stops it, runs writer as the agent user without supplementary groups, starts it again and waits until it answers.
// notReady is the error when the service is not running.
func clusterWriterCommand(ctx context.Context, r Runner, comment, notReady, writer string) (string, error) {
	return clusterWriterCommandAs(ctx, r, probeAsAgent, comment, notReady, writer)
}

func clusterWriterCommandAs(ctx context.Context, r Runner, asAgent, comment, notReady, writer string) (string, error) {
	if _, err := Connect(ctx, r); err != nil {
		return "", err
	}
	const ready = "test -x " + binPath + " && systemctl is-active --quiet kedgr </dev/null"
	if res, err := r.Run(ctx, ready, nil); err != nil || res.Code != 0 {
		return "", errors.New(notReady)
	}
	res, err := r.Run(ctx, "cat "+configPath, nil)
	if err != nil || res.Code != 0 {
		return "", errors.New("could not read the installed agent configuration")
	}
	f, _, err := decodeAgentConfig(res.Stdout, false)
	if err != nil {
		return "", err
	}
	wait := wholeSeconds((Options{}).healthTimeout(len(f.Environments)))
	return clusterWriterScript(comment, ready, f.Listen, asAgent, writer, wait), nil
}

// clusterWriterScript exits 0 when writer succeeded and the service came up again, 21 when the service did not stop, 22
// when writer failed, 23 when writer succeeded but the service did not come up, 24 when both failed, and 25 when the
// service was not running. Only writer's standard output reaches the script's.
func clusterWriterScript(comment, ready, listen, asAgent, writer string, wait int) string {
	return comment + "\n" + ready + " || exit 25\n" + `
status=21
restore_service() {
  trap - EXIT
  trap '' HUP INT TERM
  if systemctl start kedgr >/dev/null 2>&1 && (
` + waitScriptOnSuccess(binPath, listen, wait, "exit 0") + `
  ); then exit "$status"; fi
  if [ "$status" -eq 0 ]; then exit 23; fi
  exit 24
}
# The remote shell owns the service recovery even if the operator disconnects.
trap 'restore_service </dev/null' EXIT HUP INT TERM
if systemctl stop kedgr </dev/null >/dev/null 2>&1; then
  status=22
  if ` + asAgent + writer + `; then
    status=0
  fi
fi
restore_service </dev/null
`
}
