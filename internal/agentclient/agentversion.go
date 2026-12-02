package agentclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"berthy/internal/api"
	"berthy/internal/manifest"
	"berthy/internal/strictjson"
	"berthy/internal/version"
)

// Protection describes the agent's effective policy or the configured policy of a legacy agent.
type Protection uint8

const (
	ProtectionUnknown Protection = iota
	ProtectionUnprotected
	ProtectionProtected
	ProtectionLegacyUnprotected
	ProtectionLegacyProtected
)

type protectionRefusal struct {
	message string
}

func (e *protectionRefusal) Error() string { return e.message }

// IsOlderAgentError reports whether an agent protection refusal came from the local legacy probe.
func IsOlderAgentError(err error) bool {
	var refusal *protectionRefusal
	return errors.As(err, &refusal)
}

// AgentProtection reads a scoped, unambiguous protection capability from the agent.
func AgentProtection(ctx context.Context, c *http.Client, t *Target) (Protection, error) {
	client := *c
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	result, err := DoResult(ctx, &client, t.Base, t.Prefix, t.Token, "GET", "agent", "", nil)
	data, status := result.Data, result.Status
	if err != nil {
		return ProtectionUnknown, err
	}
	if status != http.StatusOK {
		message := t.Redact(Message(status, data))
		if result.Older {
			return ProtectionUnknown, &protectionRefusal{message: message}
		}
		return ProtectionUnknown, errors.New(message)
	}
	if !utf8.Valid(data) {
		return ProtectionUnknown, ErrInvalidResponse
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return ProtectionUnknown, ErrInvalidResponse
	}
	fields := make(map[string]json.RawMessage)
	fieldName := func(name string) string {
		field, _ := reflect.TypeFor[api.AgentInfo]().FieldByName(name)
		key, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		return key
	}
	projectKey, environmentKey := fieldName("Project"), fieldName("Environment")
	protectedKey, effectiveKey := fieldName("Protected"), fieldName("EffectiveProtected")
	for dec.More() {
		tok, err = dec.Token()
		if err != nil {
			return ProtectionUnknown, ErrInvalidResponse
		}
		key, ok := tok.(string)
		if !ok {
			return ProtectionUnknown, ErrInvalidResponse
		}
		var raw json.RawMessage
		if dec.Decode(&raw) != nil {
			return ProtectionUnknown, ErrInvalidResponse
		}
		for _, name := range []string{projectKey, environmentKey, protectedKey, effectiveKey} {
			if strings.EqualFold(key, name) {
				if key != name || fields[name] != nil {
					return ProtectionUnknown, ErrInvalidResponse
				}
				fields[name] = raw
			}
		}
	}
	if tok, err = dec.Token(); err != nil || tok != json.Delim('}') || dec.Decode(new(json.RawMessage)) != io.EOF {
		return ProtectionUnknown, ErrInvalidResponse
	}
	var answer api.AgentInfo
	if string(fields[projectKey]) == "null" || string(fields[environmentKey]) == "null" || json.Unmarshal(fields[projectKey], &answer.Project) != nil || json.Unmarshal(fields[environmentKey], &answer.Environment) != nil || answer.Project != t.Project || answer.Environment != t.Env {
		return ProtectionUnknown, ErrInvalidResponse
	}
	configured := fields[protectedKey]
	if string(configured) != "true" && string(configured) != "false" {
		return ProtectionUnknown, ErrInvalidResponse
	}
	if json.Unmarshal(configured, &answer.Protected) != nil {
		return ProtectionUnknown, ErrInvalidResponse
	}
	effective, present := fields[effectiveKey]
	if !present {
		if answer.Protected {
			return ProtectionLegacyProtected, nil
		}
		return ProtectionLegacyUnprotected, nil
	}
	if string(effective) == "true" {
		return ProtectionProtected, nil
	}
	if string(effective) == "false" && !answer.Protected {
		return ProtectionUnprotected, nil
	}
	return ProtectionUnknown, ErrInvalidResponse
}

// AgentVersion asks the agent of target for its version. It returns "" with no error when the agent answers without one.
// HTTPStatusError is a non-success response from the agent.
type HTTPStatusError struct{ Status int }

func (e *HTTPStatusError) Error() string { return fmt.Sprintf("agent returned HTTP %d", e.Status) }

// Identity is what the agent says about the token a request carries.
type Identity struct {
	Scope string // "read", "deploy" or "admin"
	Agent bool
}

// TokenIdentity asks the agent of t to describe t's token (GET whoami). A transport failure is returned as Do returns it; a
// non-200 answer is *HTTPStatusError; a body that is not valid UTF-8, or not one object with "scope" (one of read, deploy,
// admin) and "agent" (a JSON boolean), each exactly once and spelled exactly, is ErrInvalidResponse. Case variants of either
// key are refused, even alongside the exact key. Other keys are ignored so a later agent can add members.
func TokenIdentity(ctx context.Context, c *http.Client, t *Target) (Identity, error) {
	data, status, err := Do(ctx, c, t.Base, t.Prefix, t.Token, http.MethodGet, "whoami", "", nil)
	if err != nil {
		return Identity{}, err
	}
	if status != http.StatusOK {
		return Identity{}, &HTTPStatusError{status}
	}
	return parseIdentity(data)
}

// objectMembers reads data as one JSON object in valid UTF-8 with no key twice. A key that differs from one of exact only by case
// is refused, even alongside the exact key. Other keys are kept, so a later agent can add members.
func objectMembers(data []byte, exact ...string) (map[string]json.RawMessage, error) {
	if !utf8.Valid(data) {
		return nil, ErrInvalidResponse
	}
	var out map[string]json.RawMessage
	if strictjson.Unmarshal(data, &out) != nil || out == nil {
		return nil, ErrInvalidResponse
	}
	for key := range out {
		for _, name := range exact {
			if key != name && strings.EqualFold(key, name) {
				return nil, ErrInvalidResponse
			}
		}
	}
	return out, nil
}

// parseIdentity reads an api.CallerInfo document as TokenIdentity accepts it: valid UTF-8, one object, "scope" one of read,
// deploy, admin, and "agent" a JSON boolean, each once and spelled exactly. Other keys are ignored.
func parseIdentity(data []byte) (Identity, error) {
	scopeKey, agentKey := api.JSONField[api.CallerInfo]("Scope"), api.JSONField[api.CallerInfo]("Agent")
	members, err := objectMembers(data, scopeKey, agentKey)
	if err != nil {
		return Identity{}, err
	}
	var id Identity
	if json.Unmarshal(members[scopeKey], &id.Scope) != nil || !slices.Contains([]string{"read", "deploy", "admin"}, id.Scope) {
		return Identity{}, ErrInvalidResponse
	}
	switch string(members[agentKey]) {
	case "true":
		id.Agent = true
	case "false":
	default:
		return Identity{}, ErrInvalidResponse
	}
	return id, nil
}

// Authorization is what the agent says admission would decide for a change the calling token proposes.
type Authorization struct {
	Decision, Reason string
	Caller           Identity
}

// ParseAuthorization reads the 200 answer of POST authorization. It is ErrInvalidResponse unless the body is valid UTF-8, one
// object with no repeated key, whose "decision" and "reason" are JSON strings forming a pair in api.AuthorizationReasons and
// whose "caller" passes parseIdentity. Those three keys are spelled exactly; other top-level keys are ignored.
func ParseAuthorization(data []byte) (Authorization, error) {
	decisionKey := api.JSONField[api.AuthorizationAnswer]("Decision")
	reasonKey := api.JSONField[api.AuthorizationAnswer]("Reason")
	callerKey := api.JSONField[api.AuthorizationAnswer]("Caller")
	members, err := objectMembers(data, decisionKey, reasonKey, callerKey)
	if err != nil {
		return Authorization{}, err
	}
	decision, okDecision := jsonString(members[decisionKey])
	reason, okReason := jsonString(members[reasonKey])
	if !okDecision || !okReason || !slices.Contains(api.AuthorizationReasons[decision], reason) {
		return Authorization{}, ErrInvalidResponse
	}
	caller, err := parseIdentity(members[callerKey])
	if err != nil {
		return Authorization{}, err
	}
	return Authorization{Decision: decision, Reason: reason, Caller: caller}, nil
}

// jsonString reads raw as a JSON string. A missing member, null, or any other JSON type is not one.
func jsonString(raw json.RawMessage) (string, bool) {
	var s string
	if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

func readAgentInfo(ctx context.Context, c *http.Client, t *Target) (api.AgentInfo, error) {
	data, status, err := Do(ctx, c, t.Base, t.Prefix, t.Token, "GET", "agent", "", nil)
	if err != nil {
		return api.AgentInfo{}, err
	}
	if status != http.StatusOK {
		return api.AgentInfo{}, &HTTPStatusError{status}
	}
	var answer api.AgentInfo
	if json.Unmarshal(data, &answer) != nil {
		return api.AgentInfo{}, ErrInvalidResponse
	}
	return answer, nil
}

// CheckContext checks whether the agent identifies itself as the selected pair.
func CheckContext(ctx context.Context, c *http.Client, t *Target) error {
	answer, err := readAgentInfo(ctx, c, t)
	if err != nil {
		return err
	}
	if answer.Project != t.Project || answer.Environment != t.Env {
		return ErrInvalidResponse
	}
	return nil
}

func AgentVersion(ctx context.Context, c *http.Client, t *Target) (string, error) {
	answer, err := readAgentInfo(ctx, c, t)
	return answer.Version, err
}

// CheckAgentVersion refuses, before anything is sent, a manifest whose min_version is above the agent's release: "this manifest
// needs Berthy 0.9.0 or newer; the agent of prod runs v0.8.2: upgrade it with berthy setup". It asks the agent only when the
// manifest has a min_version and this CLI is a release build. A failed lookup or a development agent passes, so the agent's own
// check decides.
func CheckAgentVersion(ctx context.Context, c *http.Client, t *Target, m manifest.Manifest) error {
	if m.MinVersion == "" || !version.Release() {
		return nil
	}
	agent, err := AgentVersion(ctx, c, t)
	if err != nil {
		return nil
	}
	var old *manifest.TooOld
	if errors.As(m.CheckVersion(agent), &old) {
		return errors.New(t.Redact(fmt.Sprintf("this manifest needs Berthy %s or newer; the agent of %s runs %s: upgrade it with berthy setup", old.Need, t.Env, old.Have)))
	}
	return nil
}

// OlderAgentHint is the sentence to print after an agent refuses a request as invalid, when the agent runs an older release
// than this CLI, and "" otherwise. Both must be release builds, and a failed lookup gives "".
func OlderAgentHint(ctx context.Context, c *http.Client, t *Target) string {
	if !version.Release() {
		return ""
	}
	agent, err := AgentVersion(ctx, c, t)
	if err != nil {
		return ""
	}
	if cmp, ok := version.Compare(agent, version.Version); !ok || cmp >= 0 {
		return ""
	}
	return OlderAgentMessage
}

// AgentProtected reports whether the agent of target is configured for a protected environment. A failed lookup reports false:
// the agent refuses a change on a protected environment by its own rule whatever the CLI knows.
func AgentProtected(ctx context.Context, c *http.Client, t *Target) bool {
	data, status, err := Do(ctx, c, t.Base, t.Prefix, t.Token, "GET", "agent", "", nil)
	if err != nil || status != http.StatusOK {
		return false
	}
	var answer api.AgentInfo
	return json.Unmarshal(data, &answer) == nil && answer.Protected
}

// InvalidRequest reports whether an agent answer refuses a request as invalid: the agent could not decode the request's body,
// which it does for a field it does not know.
func InvalidRequest(status int, body []byte) bool {
	var reply api.Error
	return status == http.StatusBadRequest && json.Unmarshal(body, &reply) == nil && reply.Code == "bad_request" && reply.Message == "invalid request"
}
