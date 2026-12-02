package cli

import (
	"berthy/internal/agentclient"
	"berthy/internal/api"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
)

// connectionFailure is the JSON output of an agent request that got no answer. RequestID is set only for a change the agent may
// have admitted, when berthy follow can take the id as printed.
type connectionFailure struct {
	Code      string `json:"code"`
	Reason    string `json:"reason"`
	RequestID string `json:"request_id,omitempty"`
}

func printAgentRequestError(out, errout io.Writer, target agentclient.Target, err error, asJSON bool, extra ...string) {
	if errors.Is(err, agentclient.ErrInvalidResponse) {
		fmt.Fprintln(errout, "invalid agent response")
		return
	}
	reason := agentclient.ConnectionMessage(target.Base, err, requestErrorRedactor(target, extra))
	printConnectionFailure(out, errout, connectionFailure{Code: "agent_connection_failed", Reason: reason}, asJSON, reason)
}

// printChangeSendError prints a failed change send. For a change whose every answer was lost it adds, after the connection
// diagnostic, how to follow the operation the agent may have admitted; otherwise it is printAgentRequestError.
func printChangeSendError(out, errout io.Writer, target agentclient.Target, err error, asJSON bool, extra ...string) {
	var lost *agentclient.LostAnswerError
	if errors.As(err, &lost) {
		printLostAnswer(out, errout, target, lost.RequestID, err, asJSON, extra...)
		return
	}
	printAgentRequestError(out, errout, target, err, asJSON, extra...)
}

// printLostAnswer prints the connection diagnostic of a change admitted, perhaps, under id, and how to follow it. The id is
// printed only when berthy follow can take it as printed.
func printLostAnswer(out, errout io.Writer, target agentclient.Target, id string, err error, asJSON bool, extra ...string) {
	redact := requestErrorRedactor(target, extra)
	failure := connectionFailure{Code: "agent_connection_failed", Reason: agentclient.ConnectionMessage(target.Base, err, redact)}
	if !reusableRequestID(id, redact) {
		printConnectionFailure(out, errout, failure, asJSON, failure.Reason,
			"the agent may have admitted this change under the --request-id you gave: run berthy follow with that --request-id in the same environment to follow it instead of starting another")
		return
	}
	failure.RequestID = id
	printConnectionFailure(out, errout, failure, asJSON, failure.Reason, "request id: "+id,
		"the agent may have admitted this change: run berthy follow with this request id in the same environment to follow it instead of starting another")
}

// reusableRequestID reports whether id reaches the terminal unchanged, so a person can copy it to berthy follow.
// api.ValidRequestID excludes every character that terminal escaping changes; only redaction is left to check.
func reusableRequestID(id string, redact func(string) string) bool {
	return api.ValidRequestID(id) && redact(id) == id
}

func requestErrorRedactor(target agentclient.Target, extra []string) func(string) string {
	if len(extra) == 0 {
		return target.Redact
	}
	return func(s string) string { return redactSecretText(s, append([]string{target.Token}, extra...)...) }
}

// printConnectionFailure writes failure as JSON on out, or its human lines on errout.
func printConnectionFailure(out, errout io.Writer, failure connectionFailure, asJSON bool, lines ...string) {
	if asJSON {
		json.NewEncoder(out).Encode(failure) //nolint:errcheck // The agent request has already failed and the caller returns a failure.
		return
	}
	for _, line := range lines {
		fmt.Fprintln(errout, line)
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
