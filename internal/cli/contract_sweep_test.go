package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"berthy/internal/agentclient"
	"berthy/internal/api"
)

func encodeSweepResponse(t *testing.T, v any) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := json.NewEncoder(&out).Encode(v); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestSharedSecretInventoryAndSetResult(t *testing.T) {
	registry := "registry.example"
	wire := encodeSweepResponse(t, []api.SecretInfo{{Name: "REGISTRY", Registry: registry}})
	invalid := bytes.Replace(wire, []byte(`"registry.example"`), []byte("null"), 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := wire
		if r.URL.Path == "/invalid" {
			body = invalid
		}
		if _, err := w.Write(body); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	base, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	var out, errs bytes.Buffer
	rows, valid := storedSecrets(t.Context(), srv.Client(), base, "", &out, &errs, false)
	if !valid || len(rows) != 1 || rows[0].Registry != registry {
		t.Errorf("inventory %v, valid %v, error %q", rows, valid, &errs)
	}
	bad := *base
	bad.Path = "/invalid"
	if rows, valid := storedSecrets(t.Context(), srv.Client(), &bad, "", &out, &errs, false); valid {
		t.Errorf("inventory accepted null registry: %+v", rows)
	}
	set := encodeSweepResponse(t, api.SecretSetResult{OK: true, Registry: registry})
	if reply, valid := readGuideSetResult(set, registry); !valid || reply.Registry != registry {
		t.Errorf("set reply %+v, valid %v", reply, valid)
	}
	badSet := bytes.Replace(set, []byte(`"registry.example"`), []byte("null"), 1)
	if reply, valid := readGuideSetResult(badSet, ""); valid {
		t.Errorf("set reply accepted null registry: %+v", reply)
	}
}

func TestGuideSetResultRegistryPresence(t *testing.T) {
	for _, tc := range []struct {
		wire, registry string
		valid          bool
	}{
		{`{"ok":true}`, "", true},
		{`{"ok":true,"registry":""}`, "", true},
		{`{"ok":true,"registry":null}`, "", false},
		{`{"ok":true,"registry":42,"REGISTRY":"registry.example"}`, "registry.example", true},
		{`{"ok":true,"registry":"registry.example","REGISTRY":null}`, "registry.example", false},
	} {
		if reply, valid := readGuideSetResult([]byte(tc.wire), tc.registry); valid != tc.valid {
			t.Errorf("%s: reply %+v, valid %v", tc.wire, reply, valid)
		}
	}
}

func TestSharedHeldSecretPlan(t *testing.T) {
	registry := "registry.example"
	empty := []string{}
	plan := api.SecretPlan{Action: "secret set", Name: "REGISTRY", Registry: &registry, Services: &empty, ServicesError: "PRIVATE"}
	expires := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	wire := encodeSweepResponse(t, api.ApprovalHeld{ID: "held", Expires: expires, Plan: encodeSweepResponse(t, plan)})
	var out bytes.Buffer
	if !reportGuideHeld(wire, "PRIVATE", plan.Name, registry, &out, "") {
		t.Errorf("held plan rejected: %s", wire)
	}
	if got := out.String(); strings.Contains(got, "PRIVATE") || !strings.Contains(got, "[redacted]") ||
		!strings.Contains(got, api.JSONField[api.SecretPlan]("Services")+": ") ||
		!strings.Contains(got, api.JSONField[api.SecretPlan]("Exists")+": false") {
		t.Fatalf("held plan display %q", got)
	}

	registry = "[redacted]"
	out.Reset()
	wire = encodeSweepResponse(t, api.ApprovalHeld{ID: "held", Expires: expires, Plan: encodeSweepResponse(t, plan)})
	if !reportGuideHeld(wire, "", plan.Name, "registry.example", &out, "") || !strings.Contains(out.String(), "plan details were redacted") {
		t.Fatalf("redacted held plan: %q", &out)
	}
}

func TestSharedSecretDiagnosticsRedactOnlyOwnedMembers(t *testing.T) {
	message := "PRIVATE"
	for _, body := range [][]byte{
		encodeSweepResponse(t, api.SecretSetResult{Registry: message, ServicesError: message, Services: &[]api.RegistryRefresh{{Name: message}}}),
		encodeSweepResponse(t, api.SecretPlan{Registry: &message, ServicesError: message, Services: &[]string{message}}),
	} {
		got := redactRegistryJSON(body, message)
		if bytes.Contains(got, []byte(message)) || bytes.Count(got, []byte("[redacted]")) != 3 {
			t.Errorf("diagnostics %s", got)
		}
	}
}

func TestSharedPromotionRefusesRedactedDecision(t *testing.T) {
	for _, tc := range []struct {
		name string
		plan api.DeployPlan
	}{
		{"app", api.DeployPlan{App: "PRIVATE"}},
		{"image", api.DeployPlan{Image: "repo/private@sha256:PRIVATE"}},
		{"tag", api.DeployPlan{Tag: "PRIVATE"}},
		{"roles", api.DeployPlan{Roles: []string{"PRIVATE"}}},
		{"blockers", api.DeployPlan{Blockers: []string{"PRIVATE"}}},
		{"compose", api.DeployPlan{Compose: &api.ComposePlan{Project: "PRIVATE"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := encodeSweepResponse(t, tc.plan)
			wire := encodeSweepResponse(t, api.ApprovalHeld{ID: "held", Plan: plan})
			if got, err := safePromotionResponse(wire, "PRIVATE"); err == nil {
				t.Fatalf("accepted altered decision: %s", got)
			}
		})
	}
}

func TestSharedAppliedErrorMeansAbsent(t *testing.T) {
	wire := encodeSweepResponse(t, api.Error{Code: "not_deployed", Message: "app has not been deployed"})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		if _, err := w.Write(wire); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	base, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if _, present, err := readApplied(t.Context(), srv.Client(), &agentclient.Target{Base: base, Prefix: "/"}, "app"); present || err != nil {
		t.Fatalf("present %v, error %v", present, err)
	}
}

func TestSharedDeployPlanDisplay(t *testing.T) {
	diff := api.Diff{Changes: []api.DiffChange{{Area: "env", Change: "+ FEATURE"}}}
	plan := api.DeployPlan{
		App: "APP_UNDER_TEST", Diff: &diff,
		Blockers: []string{"hidden top blocker"},
		Compose:  &api.ComposePlan{Blockers: []string{"hidden compose blocker"}},
		Ingress:  &api.IngressPlan{Conflicts: []string{"hidden ingress conflict"}},
	}
	wire := encodeSweepResponse(t, plan)
	var out, errs bytes.Buffer
	if _, err := showDeployFieldPreview(&out, &agentclient.Target{}, plan.App, deployDiffPreview{Plan: wire}, nil); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); strings.Contains(got, "hidden") || strings.Contains(got, "+ FEATURE") || strings.Count(got, plan.App) != 1 {
		t.Errorf("detailed display %q", got)
	}
	for _, name := range []string{"selected", "dry-run"} {
		t.Run(name, func(t *testing.T) {
			out.Reset()
			if name == "selected" {
				if err := showImagePlan(&out, wire, "", false, ""); err != nil {
					t.Fatal(err)
				}
			} else if code := printDryRun(&out, &errs, wire); code != 0 {
				t.Fatal(&errs)
			}
			if got := out.String(); !strings.HasPrefix(got, plan.App+"\n") || strings.Count(got, "+ FEATURE") != 1 {
				t.Errorf("display %q", got)
			}
		})
	}
	held := encodeSweepResponse(t, api.ApprovalHeld{ID: "held", Plan: wire})
	out.Reset()
	if _, ok := reportHeldPlan(held, &out, &errs, false, nil, func(s string) string { return s }, &diff); !ok || strings.Contains(out.String(), "+ FEATURE") {
		t.Errorf("repeated held diff: %q", &out)
	}
	if got := diffMarkers(held, true); len(got) != 1 || got[0] != toneOK {
		t.Errorf("held diff markers %v", got)
	}
	out.Reset()
	if code := printApprovals(&out, &errs, encodeSweepResponse(t, []api.ApprovalInfo{{ID: "held", Plan: wire}}), false, false); code != 0 ||
		!strings.Contains(out.String(), "held: changes of "+plan.App) || !strings.Contains(out.String(), "+ FEATURE") {
		t.Errorf("approval list %q, error %q", &out, &errs)
	}
}

func TestSharedStyledReplies(t *testing.T) {
	style := cliStyle{color: true}
	for _, tc := range []struct {
		name     string
		shape    textShape
		response any
		want     []string
	}{
		{"doctor", shapeDoctor, api.DoctorReport{Checks: []api.Check{{Name: "check-name", Critical: true}}}, []string{style.paint(toneError, "check-name"), style.paint(toneError, "false")}},
		{"app", shapeApp, api.App{Roles: []api.Role{{Replicas: []api.Replica{{State: "failed", Health: "healthy"}}}}}, []string{style.paint(toneError, "failed"), style.paint(toneOK, "healthy")}},
		{"operation", shapeOperation, api.Operation{State: "failed", Reason: "operation-reason", Error: "operation-error"}, []string{style.paint(toneError, "failed"), style.paint(toneError, "operation-reason"), style.paint(toneError, "operation-error")}},
		{"wait", shapeWait, api.WaitResult{Status: "healthy"}, []string{style.paint(toneOK, "healthy")}},
		{"disk", shapeDF, api.DiskUsage{HostStatus: "available", DockerStatus: "unavailable"}, []string{style.paint(toneOK, "available"), style.paint(toneError, "unavailable")}},
		{"audit", shapeAudit, []api.AuditEntry{{Outcome: "approved"}}, []string{style.paint(toneOK, "approved")}},
		{"ingress", shapeIngress, api.IngressStatus{Cloudflare: "unavailable", Tunnel: &api.TunnelStatus{Status: "healthy"}}, []string{style.paint(toneError, "unavailable"), style.paint(toneOK, "healthy")}},
		{"stats", shapeStats, api.StatsSample{DockerError: "docker-error", Containers: []api.StatsContainer{{Error: "container-error"}}}, []string{style.paint(toneError, "docker-error"), style.paint(toneError, "container-error")}},
		{"history", shapeHistory, []api.HistoryEntry{{App: "api", Kind: "deploy", OperationID: "op", State: "failed", Reason: "history-reason"}}, []string{style.paint(toneError, "failed"), style.paint(toneError, "history-reason")}},
		{"secrets", shapeSecrets, []api.SecretInfo{{Name: "SECRET", Registry: "registry.example"}}, []string{style.paint(toneAccent, "SECRET")}},
		{"lock", shapeLock, api.LockStatus{Locked: true}, []string{style.paint(toneWarning, "true")}},
		{"run", shapeLock, api.LockStatus{Locked: true, Run: &api.LockRun{Apps: 2, Done: 1}}, []string{style.paint(toneMuted, "run") + ": deploy of 2 apps, 1 done\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reply any
			if err := json.Unmarshal(encodeSweepResponse(t, tc.response), &reply); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			printStyledText(&out, reply, "", style, tc.shape)
			for _, want := range tc.want {
				if !strings.Contains(out.String(), want) {
					t.Errorf("missing span %q: %q", want, &out)
				}
			}
		})
	}
}
