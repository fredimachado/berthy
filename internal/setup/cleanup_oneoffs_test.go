package setup

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"kedgr/internal/scope"
)

func TestSortOneOffs(t *testing.T) {
	id := scope.ID{Project: "shop", Environment: "dev"}
	for _, tc := range []struct {
		project, environment, kind, status string
		remove, keep                       bool
	}{
		{"shop", "dev", "post_hook", "exited", true, false},
		{"shop", "dev", "post_hook", "created", true, false},
		{"shop", "dev", "post_hook", "dead", true, false},
		{"shop", "dev", "post_hook", "running", false, true},
		{"shop", "dev", "post_hook", "paused", false, true},
		{"shop", "dev", "post_hook", "restarting", false, true},
		{"shop", "dev", "post_hook", "removing", false, true},
		{"shop", "dev", "post_hook", "future", false, true},
		{"peer", "dev", "post_hook", "exited", false, false},
		{"shop", "prod", "post_hook", "exited", false, false},
		{"shop", "dev", "", "exited", false, false},
	} {
		t.Run(fmt.Sprintf("%s/%s/%s/%s", tc.project, tc.environment, tc.kind, tc.status), func(t *testing.T) {
			c := oneOffContainer{Name: "/hook", Status: tc.status, Project: tc.project, Environment: tc.environment, OneOff: tc.kind}
			remove, kept := sortOneOffs(id, []oneOffContainer{c})
			if slices.Contains(remove, c) != tc.remove || slices.Contains(kept, c) != tc.keep ||
				len(remove)+len(kept) > 1 {
				t.Fatalf("remove %v, kept %v, want remove=%t kept=%t", remove, kept, tc.remove, tc.keep)
			}
		})
	}
}

func TestParseOneOffsRefusesBadOutput(t *testing.T) {
	id := strings.Repeat("a", 64)
	other := strings.Repeat("b", 64)
	line := fmt.Sprintf(`{"id":%q,"name":"/hook","status":"exited","project":"shop","environment":"dev","oneoff":"post_hook"}`, id)
	list := func(inspect string) string { return "1\n" + id + "\n" + inspect + "\n" }
	valid := list(line)
	for _, tc := range []struct{ name, out string }{
		{"count mismatch", "2" + valid[1:]},
		{"unlisted inspect ID", list(strings.Replace(line, id, other, 1))},
		{"duplicate listed ID", "2\n" + id + "\n" + id + "\n" + line + "\n" + line + "\n"},
		{"duplicate inspect ID", "2\n" + id + "\n" + other + "\n" + line + "\n" + line + "\n"},
		{"unknown key", list(line[:len(line)-1] + `,"extra":""}`)},
		{"repeated key", list(line[:len(line)-1] + `,"oneoff":"post_hook"}`)},
		{"missing label", list(strings.Replace(line, `,"oneoff":"post_hook"`, "", 1))},
		{"number label", list(strings.Replace(line, `"oneoff":"post_hook"`, `"oneoff":12`, 1))},
		{"bad name", list(strings.Replace(line, "/hook", "/bad name", 1))},
		{"uppercase ID", strings.ReplaceAll(valid, id, strings.ToUpper(id))},
		{"missing newline", strings.TrimSuffix(valid, "\n")},
		{"extra newline", valid + "\n"},
		{"at capture limit", strings.Repeat("x", maxCaptured-len(valid)) + valid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseOneOffs(tc.out); err == nil {
				t.Fatal("accepted invalid listing")
			}
		})
	}
	for _, tc := range []struct {
		name, out string
		want      []oneOffContainer
	}{
		{"empty", "0\n", nil},
		{"strings", valid, []oneOffContainer{{ID: id, Name: "/hook", Status: "exited", Project: "shop", Environment: "dev", OneOff: "post_hook"}}},
		{"null labels", list(fmt.Sprintf(`{"id":%q,"name":"/hook","status":"exited","project":null,"environment":null,"oneoff":null}`, id)),
			[]oneOffContainer{{ID: id, Name: "/hook", Status: "exited"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseOneOffs(tc.out)
			if err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("got %+v, %v, want %+v", got, err, tc.want)
			}
		})
	}
}
