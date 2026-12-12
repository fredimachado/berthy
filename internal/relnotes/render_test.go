package relnotes

import (
	"os"
	"reflect"
	"testing"
)

func TestRenderRelease(t *testing.T) {
	prs := []PR{
		{Number: 11, Title: "Change the manifest minimum version", URL: "https://github.com/fredimachado/kedgr/pull/11",
			Body: "```release-note\nManifests can require agent v0.10.0.\n```\n\n```upgrade-action\nUpgrade the agent **before** applying the new manifest.\n```"},
		{Number: 12, Title: "Fix exit status", URL: "https://github.com/fredimachado/kedgr/pull/12",
			Body: "```release-note\n`kedgr deploy` exits with status 2 for invalid arguments.\n```"},
		{Number: 13, Title: "Refactor the controller", URL: "https://github.com/fredimachado/kedgr/pull/13",
			Body: "```release-note\nNONE\n```"},
	}
	want, err := os.ReadFile("testdata/release.golden")
	if err != nil {
		t.Fatal(err)
	}
	if got := Render("v0.10.0", "v0.9.1", prs, nil); got != string(want) {
		t.Fatalf("release notes mismatch\ngot:\n%s\nwant:\n%s", got, want)
	}
}

func TestRenderOtherChanges(t *testing.T) {
	prs := []PR{{Number: 14, Title: "Fix a terminal redraw", URL: "https://github.com/fredimachado/kedgr/pull/14",
		Body: "Ordinary PR description."}}
	want := "## Other changes\n\n- Fix a terminal redraw ([#14](https://github.com/fredimachado/kedgr/pull/14))\n\n"
	if got := Render("v0.1.0", "", prs, nil); got != want {
		t.Fatalf("fallback mismatch\ngot:\n%s\nwant:\n%s", got, want)
	}
}

func TestRenderSkipsNoneUpgradeActions(t *testing.T) {
	t.Run("change with NONE upgrade action", func(t *testing.T) {
		prs := []PR{{
			Number: 20, Title: "Refuse -- in read commands", URL: "https://github.com/fredimachado/kedgr/pull/20",
			Body: "```release-note\nRead commands refuse --.\n```\n\n```upgrade-action\n  NONE  \n```",
		}}
		want := "## Changes\n\nRead commands refuse --.\n\n([#20](https://github.com/fredimachado/kedgr/pull/20))\n\n"
		if got := Render("v3.0.0-rc.1", "", prs, nil); got != want {
			t.Fatalf("mismatch\ngot:\n%s\nwant:\n%s", got, want)
		}
	})

	t.Run("all NONE blocks count as internal", func(t *testing.T) {
		prs := []PR{
			{
				Number: 21, Title: "Internal cleanup", URL: "https://github.com/fredimachado/kedgr/pull/21",
				Body: "```release-note\nNONE\n```\n\n```upgrade-action\nNONE\n```",
			},
			{
				Number: 22, Title: "Only NONE upgrade action", URL: "https://github.com/fredimachado/kedgr/pull/22",
				Body: "```upgrade-action\nNONE\n```",
			},
		}
		want := "## Internal\n\n2 internal PRs ([#21](https://github.com/fredimachado/kedgr/pull/21), [#22](https://github.com/fredimachado/kedgr/pull/22)).\n\n"
		if got := Render("v3.0.0-rc.1", "", prs, nil); got != want {
			t.Fatalf("mismatch\ngot:\n%s\nwant:\n%s", got, want)
		}
	})

	t.Run("NONE release note with real upgrade action is not internal", func(t *testing.T) {
		prs := []PR{{
			Number: 23, Title: "Upgrade step only", URL: "https://github.com/fredimachado/kedgr/pull/23",
			Body: "```release-note\nNONE\n```\n\n```upgrade-action\nRestart the agent.\n```",
		}}
		want := "## Upgrade actions\n\nRestart the agent.\n\n([#23](https://github.com/fredimachado/kedgr/pull/23))\n\n"
		if got := Render("v3.0.0-rc.1", "", prs, nil); got != want {
			t.Fatalf("mismatch\ngot:\n%s\nwant:\n%s", got, want)
		}
	})
}

func TestParseBlocks(t *testing.T) {
	for _, tc := range []struct {
		name     string
		body     string
		notes    []string
		upgrades []string
	}{
		{
			name: "several blocks and CRLF",
			body: "Context\r\n```release-note\r\nFirst.\r\n\r\nSecond paragraph.\r\n```\r\n" +
				"```upgrade-action\r\nUpgrade the agent.\r\n```\r\n```release-note\r\nSecond note.\r\n```\r\n" +
				"```upgrade-action\r\nUpgrade the CLI.\r\n```\r\n",
			notes:    []string{"First.\n\nSecond paragraph.", "Second note."},
			upgrades: []string{"Upgrade the agent.", "Upgrade the CLI."},
		},
		{
			name:  "unclosed block is discarded",
			body:  "```release-note\nKeep the closed block.\n```\n```upgrade-action\nDrop the unclosed block.",
			notes: []string{"Keep the closed block."},
		},
		{
			name:  "longer fence preserves nested Markdown",
			body:  "````release-note\nExample:\n\n```yaml\nmin_version: v0.10.0\n```\n`````\n",
			notes: []string{"Example:\n\n```yaml\nmin_version: v0.10.0\n```"},
		},
		{
			name: "ignore examples in unrelated fences and empty blocks",
			body: "~~~markdown\n```release-note\nExample.\n```\n~~~\n```upgrade-action\n  \n```\n" +
				"```release-note\nKeep this note.\n```",
			notes: []string{"Keep this note."},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			notes, upgrades := parseBlocks(tc.body)
			if !reflect.DeepEqual(notes, tc.notes) || !reflect.DeepEqual(upgrades, tc.upgrades) {
				t.Fatalf("parseBlocks() = (%q, %q), want (%q, %q)", notes, upgrades, tc.notes, tc.upgrades)
			}
		})
	}
}
