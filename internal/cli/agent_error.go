package cli

import (
	"berthy/internal/agentclient"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
)

func printAgentRequestError(out, errout io.Writer, target agentclient.Target, err error, asJSON bool, extra ...string) {
	if errors.Is(err, agentclient.ErrInvalidResponse) {
		fmt.Fprintln(errout, "invalid agent response")
		return
	}
	redact := target.Redact
	if len(extra) > 0 {
		redact = func(s string) string { return redactSecretText(s, append([]string{target.Token}, extra...)...) }
	}
	reason := agentclient.ConnectionMessage(target.Base, err, redact)
	if asJSON {
		//nolint:errcheck // The agent request has already failed and the caller returns a failure.
		json.NewEncoder(out).Encode(struct {
			Code   string `json:"code"`
			Reason string `json:"reason"`
		}{"agent_connection_failed", reason})
	} else {
		fmt.Fprintln(errout, reason)
	}
}

func printAgentProtectionError(out, errout io.Writer, target *agentclient.Target, err error, asJSON bool) {
	var urlErr *url.Error
	if errors.Is(err, agentclient.ErrInvalidResponse) || errors.As(err, &urlErr) {
		printAgentRequestError(out, errout, *target, err, asJSON)
		return
	}
	printAgentRefusal(errout, terminalSafe(err.Error()), !asJSON, agentclient.IsOlderAgentError(err))
}
