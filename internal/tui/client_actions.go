package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	pathpkg "path"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"berthy/internal/agentclient"
	"berthy/internal/api"

	tea "charm.land/bubbletea/v2"
)

// hasApprovalMarker recognizes even a held response with an empty ID, so it can be rejected as malformed.
func hasApprovalMarker(data []byte) bool {
	field, _ := reflect.TypeFor[api.ApprovalHeld]().FieldByName("ID")
	return bytes.Contains(data, []byte(strconv.Quote(field.Tag.Get("json"))))
}

// The requests of the actions: the changes the person confirms in the overlay, and the reads they need.

// post sends a change to the agent and reads the answer with its headers, at most 1 MiB of it. A refusal is not an error here: the
// caller reads the status. An error is an agent that could not be reached or an answer that cannot be used.
func (c *client) post(path string, body any) (data []byte, status int, header http.Header, err error) {
	var payload []byte
	if body != nil {
		if payload, err = json.Marshal(body); err != nil {
			return nil, 0, nil, err
		}
	}
	u := *c.target.Base
	u.Path, u.RawQuery = c.target.Prefix+path, ""
	resp, err := agentclient.Send(c.ctx, c.http, "POST", u.String(), c.target.Token, payload)
	if err != nil {
		return nil, 0, nil, err
	}
	defer resp.Body.Close()
	data, err = io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		return nil, 0, nil, agentclient.ErrInvalidResponse
	}
	return data, resp.StatusCode, resp.Header, nil
}

// refusal is the printable text of an answer that is not a success, with the token removed.
func (c *client) refusal(status int, data []byte) string {
	return c.target.Redact(agentclient.Message(status, data))
}

// actionFail turns an error of a request of an action into its message: a lost agent says so.
func (c *client) actionFail(id int, err error) tea.Msg {
	if errors.Is(err, agentclient.ErrInvalidResponse) {
		return actionErrMsg{id: id, text: "invalid agent response"}
	}
	if c.ctx.Err() != nil {
		return actionErrMsg{id: id, text: "stopped"}
	}
	return actionErrMsg{id: id, text: "the agent cannot be reached", network: true}
}

// readFail turns the error of a read into the message of an action.
func (c *client) readFail(id int, err error) tea.Msg {
	var refused *apiError
	if errors.As(err, &refused) {
		return actionErrMsg{id: id, status: refused.status, text: refused.text}
	}
	return c.actionFail(id, err)
}

// dryRun asks the agent for the plan of a change: the same request with dry_run set.
func (c *client) dryRun(id int, path string, body api.CompactActionRequest) tea.Cmd {
	body.DryRun = true
	return func() tea.Msg {
		data, status, _, err := c.post(path, body)
		if err != nil {
			return c.actionFail(id, err)
		}
		if status != http.StatusOK {
			return actionErrMsg{id: id, status: status, text: c.refusal(status, data)}
		}
		return planMsg{id: id, plan: json.RawMessage(data)}
	}
}

// fetchApprovalRows reads the approvals again, for an action on one of them.
func (c *client) fetchApprovalRows(id int) tea.Cmd {
	return func() tea.Msg {
		data, err := c.get("approvals", "")
		if err != nil {
			return c.readFail(id, err)
		}
		rows, err := decodeJSON[[]approvalRow](data)
		if err != nil {
			return actionErrMsg{id: id, text: "invalid agent response"}
		}
		return approvalRowsMsg{id: id, rows: rows}
	}
}

// fetchReleases reads the deploy history of an app, for the choice of a release to roll back to.
func (c *client) fetchReleases(id int, app string) tea.Cmd {
	return func() tea.Msg {
		data, err := c.get("history/"+url.PathEscape(app), "")
		if err != nil {
			return c.readFail(id, err)
		}
		rows, err := decodeJSON[[]historyRow](data)
		if err != nil {
			return actionErrMsg{id: id, text: "invalid agent response"}
		}
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].Created.After(rows[j].Created) })
		return releasesMsg{id: id, rows: rows}
	}
}

// send makes the change and tells what the agent did with it: it started an operation, held the change for approval, answered
// with a result, or refused.
func (c *client) send(id int, path string, body any) tea.Cmd {
	return func() tea.Msg {
		data, status, header, err := c.post(path, body)
		if err != nil {
			return c.actionFail(id, err)
		}
		switch {
		case status == http.StatusAccepted && (header.Get("Berthy-Approval") == "pending" || hasApprovalMarker(data)):
			var held api.ApprovalHeld
			if json.Unmarshal(data, &held) != nil || held.ID == "" {
				return actionErrMsg{id: id, text: "invalid agent response"}
			}
			return sentMsg{id: id, held: held.ID, expires: held.Expires}
		case status == http.StatusAccepted:
			var accepted api.OperationAccepted
			if json.Unmarshal(data, &accepted) != nil || accepted.OperationID == "" {
				return actionErrMsg{id: id, text: "invalid operation response"}
			}
			expected := c.target.Prefix + "operations/" + url.PathEscape(accepted.OperationID) + "/events"
			if accepted.EventsURL != expected || strings.HasPrefix(accepted.EventsURL, "//") || pathpkg.Clean(accepted.EventsURL) != accepted.EventsURL {
				return actionErrMsg{id: id, text: "invalid operation events URL"}
			}
			return sentMsg{id: id, op: accepted.OperationID, events: accepted.EventsURL}
		case status == http.StatusOK:
			return sentMsg{id: id, done: true, body: data}
		}
		return actionErrMsg{id: id, status: status, text: c.refusal(status, data)}
	}
}

// cancelOperation asks the agent to cancel the operation that the overlay follows, and says how it answered.
func (c *client) cancelOperation(id int, opID string) tea.Cmd {
	return func() tea.Msg {
		data, status, header, err := c.post("operations/"+url.PathEscape(opID)+"/cancel", api.DryRunRequest{DryRun: false})
		if err != nil {
			return cancelMsg{id: id, kind: cancelUnreachable, text: "the agent cannot be reached: nothing was cancelled that the agent has not confirmed"}
		}
		switch {
		case status == http.StatusAccepted && (header.Get("Berthy-Approval") == "pending" || hasApprovalMarker(data)):
			var held api.ApprovalHeld
			if json.Unmarshal(data, &held) != nil || held.ID == "" {
				return cancelMsg{id: id, kind: cancelUnreachable, text: "invalid agent response"}
			}
			return cancelMsg{id: id, kind: cancelHeld, text: held.ID}
		case status == http.StatusOK:
			return cancelMsg{id: id, kind: cancelAccepted}
		}
		return cancelMsg{id: id, kind: cancelRefused, text: c.refusal(status, data)}
	}
}

// followOperation follows an operation until it ends and sends what happens: opEventMsg for each event and opDoneMsg at the
// end. It reads the event stream and reconnects when it drops, skipping the events it has already shown; when a stream ends
// without the operation's last event it asks for the operation's state, as the CLI does.
func (c *client) followOperation(ctx context.Context, id int, opID, eventsURL string, send func(tea.Msg)) {
	seen, failures := 0, 0
	for ctx.Err() == nil {
		finished := false
		u := *c.target.Base
		u.Path, u.RawQuery = eventsURL, ""
		streamCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		resp, err := agentclient.Send(streamCtx, c.stream, "GET", u.String(), c.target.Token, nil)
		if err == nil {
			if resp.StatusCode == http.StatusOK {
				n := 0
				_ = agentclient.ReadEvents(streamCtx, resp.Body, func(event, data string) error { //nolint:errcheck // A terminal event or the status lookup below decides completion.
					n++
					if n <= seen {
						return nil
					}
					seen = n
					if event == "terminal" {
						if done, err := c.doneMsg(id, data); err == nil {
							finished = true
							send(done)
						}
						return agentclient.ErrStopEvents
					}
					send(opEventMsg{id: id, text: c.target.Redact(eventText(event, data))})
					return nil
				})
			}
			resp.Body.Close() //nolint:errcheck // A terminal event or the status lookup decides completion.
		}
		cancel()
		if finished {
			return
		}
		data, status, e := agentclient.Do(ctx, c.http, c.target.Base, c.target.Prefix, c.target.Token, "GET", "operations/"+url.PathEscape(opID), "", nil)
		if e == nil && status == http.StatusOK {
			failures = 0
			var op api.Operation
			if json.Unmarshal(data, &op) != nil || op.State == "" {
				send(actionErrMsg{id: id, text: "the operation's outcome is unknown", lost: true})
				return
			}
			if op.State != "running" {
				done, err := c.doneMsg(id, `{"operation":`+string(data)+`}`)
				if err != nil {
					send(actionErrMsg{id: id, text: "the operation's outcome is unknown", lost: true})
					return
				}
				send(done)
				return
			}
		} else if failures++; failures >= 3 {
			send(actionErrMsg{id: id, text: "the operation's outcome is unknown", lost: true})
			return
		}
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
		}
	}
}

// doneMsg reads the end of an operation from the terminal event, or from the operation itself.
func (c *client) doneMsg(id int, data string) (opDoneMsg, error) {
	var v api.TerminalEvent
	if err := json.Unmarshal([]byte(data), &v); err != nil {
		return opDoneMsg{}, err
	}
	state := v.Operation.State
	if state == "" {
		state = v.Status
	}
	if state == "" || state == "running" {
		return opDoneMsg{}, errors.New("terminal result has no final state")
	}
	reason := v.Operation.Reason
	if reason == "" {
		reason = v.Operation.Error
	}
	return opDoneMsg{id: id, state: sanitize(state), reason: c.target.Redact(sanitize(reason))}, nil
}

// eventText is one line for an event of an operation: its name, and the step or reason it carries.
func eventText(event, data string) string {
	var legacy map[string]any
	if json.Unmarshal([]byte(data), &legacy) != nil {
		return sanitize(event)
	}
	legacyString := func(key string) string {
		value, _ := legacy[key].(string)
		return value
	}
	step, role, reason, state := legacyString(api.JSONField[api.StepEvent]("Step")), legacyString(api.JSONField[api.RolloutEvent]("Role")), legacyString(api.JSONField[api.OutcomeEvent]("Reason")), legacyString(api.JSONField[api.OutcomeEvent]("State"))
	switch event {
	case "rollout":
		var v api.RolloutEvent
		_ = json.Unmarshal([]byte(data), &v)
		role = v.Role
	case "step":
		var v api.StepEvent
		_ = json.Unmarshal([]byte(data), &v)
		step = v.Step
	case "verify":
		var v api.VerifyEvent
		_ = json.Unmarshal([]byte(data), &v)
		step, role = v.Step, v.Role
	case "blocked", "conflict":
		var v api.ReasonEvent
		_ = json.Unmarshal([]byte(data), &v)
		reason = v.Reason
	case "succeeded", "failed", "rolled_back", "interrupted", "recovery_required":
		var v api.OutcomeEvent
		_ = json.Unmarshal([]byte(data), &v)
		reason, state = v.Reason, v.State
	}
	for _, text := range []string{step, legacyString(api.JSONField[api.LegacyEvent]("Message")), reason, legacyString(api.JSONField[api.LegacyEvent]("Detail"))} {
		if text != "" {
			return sanitize(text)
		}
	}
	text := sanitize(strings.ReplaceAll(event, "_", " "))
	for _, value := range []string{role, legacyString(api.JSONField[api.LegacyEvent]("Name")), state} {
		if value != "" {
			text += " " + sanitize(value)
		}
	}
	return text
}
