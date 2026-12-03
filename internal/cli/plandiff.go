package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"berthy/internal/agentclient"
	"berthy/internal/api"
	"berthy/internal/deploy"
	"berthy/internal/strictjson"

	"github.com/distribution/reference"
)

type deployDiffPreview struct {
	Plan   []byte
	Base   int64
	Fields []deploy.DiffField
}

type deployPlanBlockers []string

func (deployPlanBlockers) Error() string { return "deploy plan has blockers" }

func readDeployBlockers(raw json.RawMessage) (deployPlanBlockers, error) {
	if raw == nil {
		return nil, nil
	}
	var values []*string
	if json.Unmarshal(raw, &values) != nil || values == nil {
		return nil, errors.New("invalid agent deploy plan")
	}
	var blockers deployPlanBlockers
	for _, v := range values {
		if v == nil {
			return nil, errors.New("invalid agent deploy plan")
		}
		blockers = append(blockers, *v)
	}
	return blockers, nil
}

func readDeployDiffPreview(data []byte) (deployDiffPreview, error) {
	invalid := errors.New("invalid agent deploy plan")
	var plan map[string]json.RawMessage
	if !utf8.Valid(data) || strictjson.Unmarshal(data, &plan) != nil || plan == nil {
		return deployDiffPreview{}, invalid
	}
	releaseDiffKey := api.JSONField[api.DeployFieldPreview]("ReleaseDiff")
	for key := range plan {
		if key != releaseDiffKey && strings.EqualFold(key, releaseDiffKey) {
			return deployDiffPreview{}, invalid
		}
	}
	raw := plan[releaseDiffKey]
	if raw == nil {
		return deployDiffPreview{Plan: data, Base: -1}, nil
	}
	var shared api.ReleaseDiff
	var members map[string]json.RawMessage
	var compact api.Diff
	baseKey := api.JSONField[api.ReleaseDiff]("Base")
	diffKey := api.JSONField[api.DeployPlan]("Diff")
	if strictjson.Unmarshal(raw, &shared) != nil || json.Unmarshal(raw, &members) != nil || members[baseKey] == nil || bytes.Equal(bytes.TrimSpace(members[baseKey]), []byte("null")) || shared.Base < 0 || shared.Fields == nil ||
		!validImageDiff(plan[diffKey]) || json.Unmarshal(plan[diffKey], &compact) != nil ||
		compact.New != (shared.Base == 0) || (shared.Base == 0 && len(shared.Fields) != 0) {
		return deployDiffPreview{}, invalid
	}
	var fieldMembers []map[string]json.RawMessage
	if json.Unmarshal(members[api.JSONField[api.ReleaseDiff]("Fields")], &fieldMembers) != nil || len(fieldMembers) != len(shared.Fields) {
		return deployDiffPreview{}, invalid
	}
	for i, row := range shared.Fields {
		if len(row.Path) == 0 || len(row.Path) > deploy.MaxDiffFieldPathDepth {
			return deployDiffPreview{}, invalid
		}
		for _, component := range row.Path {
			if component == "" {
				return deployDiffPreview{}, invalid
			}
		}
		fields := fieldMembers[i]
		if fields[api.JSONField[api.DiffField]("Before")] != nil && row.Before == nil || fields[api.JSONField[api.DiffField]("After")] != nil && row.After == nil {
			return deployDiffPreview{}, invalid
		}
		if fields[api.JSONField[api.DiffField]("Note")] != nil {
			if row.Note == "" || row.Before != nil || row.After != nil {
				return deployDiffPreview{}, invalid
			}
		} else if row.Before == nil && row.After == nil {
			return deployDiffPreview{}, invalid
		}
	}
	preview := deployDiffPreview{Base: shared.Base, Fields: shared.Fields}
	delete(plan, releaseDiffKey)
	preview.Plan, _ = json.Marshal(plan) //nolint:errcheck // Every raw member was decoded from the validated JSON object.
	return preview, nil
}

func printDeployDiff(w io.Writer, project, env, app string, d deploy.Diff, fields []deploy.DiffField, s cliStyle) error {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "Deploy %s/%s app %s\n", terminalSafe(project), terminalSafe(env), terminalSafe(app))
	if len(fields) == 0 {
		fmt.Fprintln(&buf, "  "+(deploy.Diff{New: d.New}).Lines()[0])
		return writeDeployOutput(w, &buf)
	}
	var parents []string
	for _, row := range fields {
		path := row.Path
		next := path[:len(path)-1]
		shared := 0
		for shared < min(len(parents), len(next)) && parents[shared] == next[shared] {
			shared++
		}
		for i := shared; i < len(next); i++ {
			fmt.Fprintln(&buf, strings.Repeat("  ", i+1)+terminalSafe(next[i])+":")
		}
		parents = next
		indent := strings.Repeat("  ", len(path))
		name := terminalSafe(path[len(path)-1])
		if row.Note != "" {
			if path[0] != "compose" {
				name += ": "
			} else {
				name = ""
			}
			fmt.Fprintln(&buf, indent+name+terminalSafe(row.Note))
			continue
		}
		writeSide := func(value *string, sign string, tone cliTone) {
			if value == nil {
				return
			}
			text := terminalSafe(*value)
			if text == "" {
				text = `""`
			}
			fmt.Fprintln(&buf, indent+s.paint(tone, sign+name+": "+text))
		}
		writeSide(row.Before, "- ", toneError)
		writeSide(row.After, "+ ", toneOK)
	}
	return writeDeployOutput(w, &buf)
}

// showDeployFieldPreview writes the comparison and the checked selection before any confirmation or admission.
func showDeployFieldPreview(out io.Writer, target *agentclient.Target, app string, preview deployDiffPreview, blockers deployPlanBlockers) (*deploy.Diff, error) {
	plan, err := safeDeployPlan(preview.Plan, target.Token, false)
	if err != nil {
		return nil, err
	}
	var raw api.DeployPlan
	if json.Unmarshal(preview.Plan, &raw) != nil || raw.Diff == nil {
		return nil, errors.New("invalid agent deploy plan")
	}
	delete(plan, api.JSONField[api.DeployPlan]("App"))
	delete(plan, api.JSONField[api.DeployPlan]("Diff"))
	delete(plan, api.JSONField[api.DeployPlan]("Blockers"))
	if compose, ok := plan[api.JSONField[api.DeployPlan]("Compose")].(map[string]any); ok {
		delete(compose, api.JSONField[api.ComposePlan]("Blockers"))
	}
	if ingress, ok := plan[api.JSONField[api.DeployPlan]("Ingress")].(map[string]any); ok {
		delete(ingress, api.JSONField[api.IngressPlan]("Conflicts"))
	}
	redact := func(s string) string { return redactSecretText(s, target.Token) }
	for i := range preview.Fields {
		row := &preview.Fields[i]
		for j, key := range row.Path {
			row.Path[j] = redact(key)
		}
		if row.Before != nil {
			*row.Before = redact(*row.Before)
		}
		if row.After != nil {
			*row.After = redact(*row.After)
		}
		row.Note = redact(row.Note)
	}
	s := styleFor(out, true)
	var buf bytes.Buffer
	if err := printDeployDiff(&buf, redact(target.Project), redact(target.Env), redact(app), *raw.Diff, preview.Fields, s); err != nil {
		return nil, err
	}
	printStyledText(&buf, plan, "", s, shapeGeneric)
	if len(blockers) != 0 {
		fmt.Fprintln(&buf, "blockers:")
		seen := make(map[string]bool, len(blockers))
		for _, reason := range blockers {
			safe := terminalSafe(redact(reason))
			if !seen[safe] {
				fmt.Fprintln(&buf, "  - "+s.paint(toneError, safe))
				seen[safe] = true
			}
		}
	}
	return raw.Diff, writeDeployOutput(out, &buf)
}

type deployFieldRequestError struct{ err error }

func (e *deployFieldRequestError) Error() string { return e.err.Error() }
func (e *deployFieldRequestError) Unwrap() error { return e.err }

// requestDeployFieldPreview validates the plan before binding req to its comparison.
func requestDeployFieldPreview(ctx context.Context, client *http.Client, target *agentclient.Target, req *api.DeployRequest, appliedID int64, keptTag string, errout io.Writer, human bool) (*deployDiffPreview, bool, error) {
	m := &req.Manifest
	var selected reference.Named
	var image, tag string
	if m.Apps[req.App].Kind == "image" {
		version := req.Version
		tag = req.VersionTag
		if req.KeepVersion {
			version, tag = req.KeepDigest, keptTag
		}
		var err error
		selected, err = m.ImageReference(req.App, version)
		if err != nil {
			return nil, false, err
		}
		if _, pinned := selected.(reference.Canonical); pinned {
			image = selected.String()
		}
		if tagged, ok := selected.(reference.NamedTagged); ok && tag == "" {
			tag = tagged.Tag()
		}
	}
	previewReq := *req
	previewReq.DryRun = true
	payload, err := json.Marshal(previewReq)
	if err != nil {
		return nil, false, errors.New("deploy preview failed")
	}
	progress := startWait(errout, human, "Planning deploy")
	result, err := agentclient.DoResult(ctx, client, target.Base, target.Prefix, target.Token, "POST", "deploys", "diff=fields", payload)
	progress.Close()
	if err != nil {
		if errors.Is(err, agentclient.ErrInvalidResponse) {
			return nil, false, fmt.Errorf("deploy preview failed: %w", err)
		}
		return nil, false, &deployFieldRequestError{err}
	}
	if result.Status != http.StatusOK {
		return nil, result.Older, errors.New(agentclient.Message(result.Status, result.Data))
	}
	preview, err := readDeployDiffPreview(result.Data)
	if err != nil {
		return nil, false, err
	}
	var blockers deployPlanBlockers
	err = batchPlan(preview.Plan, m, target.Env, *req, image, tag, target.Token, false)
	if err != nil && !errors.As(err, &blockers) {
		return nil, false, err
	}
	if preview.Base >= 0 {
		if (appliedID > 0 && preview.Base != appliedID) || (req.ExpectedApplied != nil && preview.Base != *req.ExpectedApplied) {
			return nil, false, errors.New("applied release changed since its version was read")
		}
	}
	if err != nil {
		return &preview, false, err
	}
	if preview.Base >= 0 {
		if selected != nil && image == "" {
			var plan api.DeployPlan
			if json.Unmarshal(preview.Plan, &plan) != nil {
				return nil, false, errors.New("invalid agent deploy plan")
			}
			req.Version, req.VersionTag = plan.Image, tag
		}
		req.ExpectedApplied = &preview.Base
	}
	return &preview, false, nil
}

var errDeployFieldUnavailable = errors.New("deploy field detail is unavailable; upgrade the agent or run without --diff")

func renderDeployFieldPreview(out io.Writer, target *agentclient.Target, app string, preview *deployDiffPreview, blockers deployPlanBlockers, dry bool) (*deploy.Diff, error) {
	if preview.Base >= 0 {
		return showDeployFieldPreview(out, target, app, *preview, blockers)
	}
	if !dry {
		return nil, errDeployFieldUnavailable
	}
	if err := showImagePlan(out, preview.Plan, target.Token, false, ""); err != nil {
		return nil, err
	}
	_, err := fmt.Fprintln(out, "deploy field detail is unavailable")
	return nil, err
}

func reportDeployFieldError(errout io.Writer, target *agentclient.Target, err error, older bool, human bool) int {
	printAgentRefusal(errout, safeSecretText(err.Error(), target.Token), human, older)
	return 1
}

const exitDeployChanged = 5

func finishDetailedPreview(out, errout io.Writer, target *agentclient.Target, app string, preview *deployDiffPreview, blockers deployPlanBlockers, asJSON bool) int {
	fail := func(err error) int { return reportDeployFieldError(errout, target, err, false, !asJSON) }
	if preview.Base < 0 {
		return fail(errors.New("deploy field comparison unavailable"))
	}
	var err error
	if asJSON {
		err = showImagePlan(out, preview.Plan, target.Token, true, "")
	} else {
		_, err = showDeployFieldPreview(out, target, app, *preview, blockers)
	}
	if err != nil {
		return fail(err)
	}
	if len(blockers) != 0 {
		return fail(blockers)
	}
	if preview.Base == 0 || len(preview.Fields) != 0 {
		return exitDeployChanged
	}
	return 0
}

func reportDeployFieldRequestError(out, errout io.Writer, target *agentclient.Target, err error, older, asJSON bool) int {
	var requestErr *deployFieldRequestError
	if errors.As(err, &requestErr) {
		printAgentRequestError(out, errout, *target, requestErr.err, asJSON)
		return 1
	}
	return reportDeployFieldError(errout, target, err, older, !asJSON)
}

func runDeployFieldPreview(ctx context.Context, client *http.Client, target *agentclient.Target, f commandFlags, req api.DeployRequest, confirm bool, out, errout io.Writer) int {
	fail := func(err error) int { return reportDeployFieldError(errout, target, err, false, !f.json) }
	preview, older, err := requestDeployFieldPreview(ctx, client, target, &req, 0, "", errout, !f.json)
	var blockers deployPlanBlockers
	if err != nil && !errors.As(err, &blockers) {
		return reportDeployFieldRequestError(out, errout, target, err, older, f.json)
	}
	if f.detailedExitCode {
		return finishDetailedPreview(out, errout, target, req.App, preview, blockers, f.json)
	}
	shown, err := renderDeployFieldPreview(out, target, req.App, preview, blockers, f.dry)
	if err != nil {
		return fail(err)
	}
	if len(blockers) != 0 && (!f.dry || confirm) {
		return fail(blockers)
	}
	if f.dry {
		return 0
	}
	if confirm {
		yes, err := confirmDeploy(ctx, os.Stdin, out)
		if errors.Is(err, errConfirmInterrupted) {
			return 130
		}
		if err != nil {
			return fail(err)
		}
		if !yes || ctx.Err() != nil {
			return fail(errors.New("deploy cancelled"))
		}
	}
	req.DryRun = false
	f.shownDeployDiff = shown
	return sendCommand(ctx, client, target.Base, target.Prefix, target.Token, "POST", "deploys", req, f, "deploy", out, errout)
}

func takeDiff(plan map[string]any) (deploy.Diff, bool) {
	diffKey := api.JSONField[api.DeployPlan]("Diff")
	raw, ok := plan[diffKey]
	if !ok {
		return deploy.Diff{}, false
	}
	b, err := json.Marshal(raw)
	var d deploy.Diff
	if err != nil || json.Unmarshal(b, &d) != nil {
		return deploy.Diff{}, false
	}
	delete(plan, diffKey)
	return d, true
}

func diffMarker(change string) cliTone {
	switch {
	case strings.HasPrefix(change, "+ "):
		return toneOK
	case strings.HasPrefix(change, "- "):
		return toneError
	case strings.HasPrefix(change, "~ "):
		return toneWarning
	default:
		return tonePlain
	}
}

// diffMarkers retains only classification from redacted, unsanitized text.
func diffMarkers(data []byte, held bool, tokens ...string) []cliTone {
	var plan map[string]any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if dec.Decode(&plan) != nil || dec.Decode(new(any)) != io.EOF {
		return []cliTone{}
	}
	if held {
		plan, _ = plan[api.JSONField[api.ApprovalHeld]("Plan")].(map[string]any)
	}
	d, ok := takeDiff(plan)
	if !ok {
		return []cliTone{}
	}
	tones := make([]cliTone, len(d.Changes))
	for i, c := range d.Changes {
		tones[i] = diffMarker(redactSecretText(c.Change, tokens...))
	}
	return tones
}

func printStyledDiff(w io.Writer, indent string, d deploy.Diff, s cliStyle) {
	printStyledDiffMarkers(w, indent, d, s, nil)
}

func printStyledDiffMarkers(w io.Writer, indent string, d deploy.Diff, s cliStyle, markers []cliTone) {
	lines := d.Lines()
	for i, line := range lines {
		if !d.New && len(d.Changes) > 0 && i < len(d.Changes) && strings.HasSuffix(line, d.Changes[i].Change) {
			change := d.Changes[i].Change
			area := line[:len(line)-len(change)]
			tone := diffMarker(change)
			if markers != nil {
				tone = tonePlain
				if i < len(markers) {
					tone = markers[i]
				}
			}
			if tone != tonePlain && len(change) >= 2 {
				change = s.paint(tone, terminalSafe(change[:2])) + terminalSafe(change[2:])
			} else {
				change = terminalSafe(change)
			}
			fmt.Fprintln(w, indent+s.paint(toneMuted, terminalSafe(area))+change)
		} else {
			fmt.Fprintln(w, indent+terminalSafe(line))
		}
	}
}

// printDryRun prints the plan of a dry-run deploy or rollback as text: the app, what it changes, then the rest of the plan.
// A plan without a diff, such as an adoption's, prints as any answer does.
func printDryRun(out, errout io.Writer, b []byte) int {
	var v any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if dec.Decode(&v) != nil || dec.Decode(&struct{}{}) != io.EOF {
		fmt.Fprintln(errout, "invalid agent response")
		return 1
	}
	plan, ok := v.(map[string]any)
	if !ok {
		printText(out, v, "")
		return 0
	}
	diff, ok := takeDiff(plan)
	if !ok {
		printText(out, plan, "")
		return 0
	}
	app, _ := plan[api.JSONField[api.DeployPlan]("App")].(string)
	delete(plan, api.JSONField[api.DeployPlan]("App"))
	fmt.Fprintln(out, terminalSafe(app))
	printStyledDiff(out, "  ", diff, styleFor(out, true))
	if len(plan) > 0 {
		printText(out, plan, "")
	}
	return 0
}

// printDiff prints the answer of history --diff: the lines of a diff.
func printDiff(out, errout io.Writer, b []byte) int {
	var d deploy.Diff
	if json.Unmarshal(b, &d) != nil {
		fmt.Fprintln(errout, "invalid agent response")
		return 1
	}
	printStyledDiff(out, "", d, styleFor(out, true))
	return 0
}

// releaseNumber reports whether s is the number of a release: a whole number from 1.
func releaseNumber(s string) bool {
	n, err := strconv.ParseInt(s, 10, 64)
	return err == nil && n >= 1
}
