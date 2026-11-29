package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlanResponseWire(t *testing.T) {
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("..", "api", "testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	preview, err := readDeployDiffPreview(read("plan-field-first.golden"))
	if err != nil || preview.Base != 0 || preview.Fields == nil || len(preview.Fields) != 0 {
		t.Fatalf("first preview %+v: %v", preview, err)
	}
	changed, err := readDeployDiffPreview(read("plan-field-changed.golden"))
	if err != nil || changed.Base != 1 || len(changed.Fields) != 1 || changed.Fields[0].After == nil || *changed.Fields[0].After != "1" {
		t.Fatalf("changed preview %+v: %v", changed, err)
	}
	var old map[string]json.RawMessage
	if json.Unmarshal(preview.Plan, &old) != nil || string(old["diff"]) != `{"new":true}` {
		t.Fatalf("compact plan %s", preview.Plan)
	}
	legacy := []byte(`{"app":"api","image":"x","roles":[],"diff":{"new":true}}`)
	if p, err := readDeployDiffPreview(legacy); err != nil || p.Base != -1 || !bytes.Equal(p.Plan, legacy) {
		t.Fatalf("legacy %+v %v", p, err)
	}
	var rows map[string]string
	if err := json.Unmarshal(read("deploy-previews.json"), &rows); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, wire, want string
		print            func(*bytes.Buffer, *bytes.Buffer, []byte) int
	}{
		{"remove", rows["remove"], "remove api (image)", func(out, errs *bytes.Buffer, b []byte) int { return printRemovePlan(out, errs, b) }},
		{"destroy", rows["destroy"], "destroy lab", func(out, errs *bytes.Buffer, b []byte) int { return printDestroyPlan(out, errs, b, "lab") }},
		{"restore", string(read("plan-restore-volume.golden")), "into volume restored-1", func(out, errs *bytes.Buffer, b []byte) int { return printRestorePlan(out, errs, b) }},
		{"apply", string(read("plan-apply.golden")), "probes: + site", func(out, errs *bytes.Buffer, b []byte) int { return printApply(out, errs, b, true) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, errs bytes.Buffer
			if code := tc.print(&out, &errs, []byte(tc.wire)); code != 0 || !strings.Contains(out.String(), tc.want) {
				t.Fatalf("exit %d out %q err %q", code, out.String(), errs.String())
			}
		})
	}
}
