package main

import (
	"errors"
	"strings"
	"testing"
)

const (
	repo       = "fredimachado/berthy"
	prSubject  = "1111111111111111111111111111111111111111 Fix a redraw (#11)\n"
	pr11       = `{"number":11,"title":"Fix a redraw","url":"https://github.com/fredimachado/berthy/pull/11"}`
	headSHA    = "4444444444444444444444444444444444444444"
	versionTag = "v0.10.0"
)

type lookup struct {
	body string
	err  error
}

func fixtureOutput(t *testing.T, tags string, history map[string]string, prs map[string]lookup) func(string, ...string) (string, error) {
	t.Helper()
	return func(name string, args ...string) (string, error) {
		if name == "git" {
			switch args[0] {
			case "tag":
				return tags, nil
			case "rev-parse":
				return headSHA + "\n", nil
			case "log":
				if args[3] != "--format=%H %s" {
					t.Fatalf("git log format %q, want SHA and subject", args[3])
				}
				log, ok := history[args[4]]
				if !ok {
					t.Fatalf("unexpected git log range %q", args[4])
				}
				return log, nil
			}
		}
		if name == "gh" {
			number, ok := strings.CutPrefix(args[3], "repos/"+repo+"/pulls/")
			if pr, found := prs[number]; ok && found {
				return pr.body, pr.err
			}
		}
		t.Fatalf("unexpected command %s %q", name, args)
		return "", nil
	}
}

func TestRunIncludesDirectCommits(t *testing.T) {
	const direct = "2222222222222222222222222222222222222222 Update the examples"
	output := fixtureOutput(t, "v0.9.1\n"+versionTag+"\n", map[string]string{
		"refs/tags/v0.9.1..refs/tags/" + versionTag: prSubject + direct + "\n",
	}, map[string]lookup{"11": {body: pr11}})

	var stdout, stderr strings.Builder
	if code := run([]string{versionTag}, repo, &stdout, &stderr, output); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}

	notes := stdout.String()
	if !strings.HasPrefix(notes, "## Other changes\n") {
		t.Errorf("expected Other changes, got %q", notes)
	}
	for _, want := range []string{
		"- Fix a redraw ([#11](https://github.com/fredimachado/berthy/pull/11))",
		"- Update the examples ([commit](https://github.com/fredimachado/berthy/commit/2222222222222222222222222222222222222222))",
	} {
		if n := strings.Count(notes, want); n != 1 {
			t.Errorf("got %d occurrences of %q, want 1, in:\n%s", n, want, notes)
		}
	}
}

func TestRunUsesStableBaseForStableNotes(t *testing.T) {
	const tags = "v0.9.1\nv0.10.0-rc.1\nv0.10.0-rc.2\nv0.10.0\n"
	const upgrade = "Upgrade the agent first."
	prs := map[string]lookup{"11": {body: `{"number":11,"title":"Upgrade","url":"https://github.com/fredimachado/berthy/pull/11","body":"` +
		"```upgrade-action\\n" + upgrade + "\\n```" + `"}`}}

	for _, tc := range []struct {
		name, current, tags string
		history             map[string]string
		wantBase            string
		wantUpgrade         bool
	}{
		{
			name: "stable", current: versionTag, tags: tags,
			history: map[string]string{
				"refs/tags/v0.9.1..refs/tags/v0.10.0":       prSubject,
				"refs/tags/v0.10.0-rc.2..refs/tags/v0.10.0": "",
			},
			wantBase: "v0.9.1", wantUpgrade: true,
		},
		{
			name: "later RC", current: "v0.10.0-rc.2", tags: tags,
			history:  map[string]string{"refs/tags/v0.10.0-rc.1..refs/tags/v0.10.0-rc.2": ""},
			wantBase: "v0.10.0-rc.1",
		},
		{
			name: "first stable", current: "v0.9.1", tags: "v0.9.1-rc.1\nv0.9.1\n",
			history:     map[string]string{"refs/tags/v0.9.1": prSubject, "refs/tags/v0.9.1-rc.1..refs/tags/v0.9.1": ""},
			wantUpgrade: true,
		},
		{
			name: "preview", tags: "v0.9.1\nv0.10.0-rc.1\n",
			history:  map[string]string{"refs/tags/v0.9.1..HEAD": prSubject, "refs/tags/v0.10.0-rc.1..HEAD": ""},
			wantBase: "v0.9.1", wantUpgrade: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var args []string
			target := headSHA
			if tc.current != "" {
				args = []string{tc.current}
				target = tc.current
			}
			var stdout, stderr strings.Builder
			if code := run(args, repo, &stdout, &stderr, fixtureOutput(t, tc.tags, tc.history, prs)); code != 0 {
				t.Fatalf("exit %d: %s", code, stderr.String())
			}
			notes := stdout.String()
			hasUpgrade := strings.Contains(notes, "## Upgrade actions\n\n"+upgrade)
			if hasUpgrade != tc.wantUpgrade {
				t.Errorf("upgrade action present = %t, want %t, in:\n%s", hasUpgrade, tc.wantUpgrade, notes)
			}
			if tc.wantBase == "" {
				if strings.Contains(notes, "/compare/") {
					t.Errorf("first stable release has a compare link:\n%s", notes)
				}
			} else if want := "https://github.com/" + repo + "/compare/" + tc.wantBase + "..." + target; !strings.Contains(notes, want) {
				t.Errorf("missing compare link %s in:\n%s", want, notes)
			}
		})
	}
}

func TestRunDoesNotWritePartialNotes(t *testing.T) {
	for _, tc := range []struct {
		name string
		pr   lookup
		want string
	}{
		{"lookup error", lookup{err: errors.New("API unavailable")}, "read PR #12: API unavailable"},
		{"malformed JSON", lookup{body: "{"}, "decode PR #12:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			history := map[string]string{
				"refs/tags/v0.9.1..refs/tags/" + versionTag: prSubject + "3333333333333333333333333333333333333333 Fix a deploy (#12)\n",
			}
			fixture := fixtureOutput(t, "v0.9.1\n"+versionTag+"\n", history, map[string]lookup{"11": {body: pr11}, "12": tc.pr})
			var requests []string
			output := func(name string, args ...string) (string, error) {
				if name == "gh" {
					requests = append(requests, args[3])
				}
				return fixture(name, args...)
			}
			var stdout, stderr strings.Builder
			if code := run([]string{versionTag}, repo, &stdout, &stderr, output); code == 0 {
				t.Error("got exit 0, want a failure")
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty output", stdout.String())
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("stderr = %q, want diagnostic containing %q", stderr.String(), tc.want)
			}
			if want := "repos/" + repo + "/pulls/11,repos/" + repo + "/pulls/12"; strings.Join(requests, ",") != want {
				t.Errorf("PR lookups = %v, want %s", requests, want)
			}
		})
	}
}

func TestPreviousTag(t *testing.T) {
	tags := []string{"v0.9.1", "v0.10.0-rc.10", "v0.10.0", "v0.10.0-rc.2", "v0.11.0", "vother", "9.0.0"}
	for _, tc := range []struct {
		current string
		want    string
	}{
		{"v0.10.0", "v0.9.1"},
		{"v0.10.0-rc.10", "v0.10.0-rc.2"},
		{"v0.9.1", ""},
		{"", "v0.11.0"},
	} {
		if got := previousTag(tags, tc.current); got != tc.want {
			t.Errorf("previousTag(tags, %q) = %q, want %q", tc.current, got, tc.want)
		}
	}
}
