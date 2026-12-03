package relnotes

import (
	"os"
	"reflect"
	"testing"
)

func TestRenderRelease(t *testing.T) {
	prs := []PR{
		{Number: 11, Title: "Change the manifest minimum version", URL: "https://github.com/fredimachado/berthy/pull/11",
			Body: "```release-note\nManifests can require agent v0.10.0.\n```\n\n```upgrade-action\nUpgrade the agent **before** applying the new manifest.\n```"},
		{Number: 12, Title: "Fix exit status", URL: "https://github.com/fredimachado/berthy/pull/12",
			Body: "```release-note\n`berthy deploy` exits with status 2 for invalid arguments.\n```"},
		{Number: 13, Title: "Refactor the controller", URL: "https://github.com/fredimachado/berthy/pull/13",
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
	prs := []PR{{Number: 14, Title: "Fix a terminal redraw", URL: "https://github.com/fredimachado/berthy/pull/14",
		Body: "Ordinary PR description."}}
	want := "## Other changes\n\n- Fix a terminal redraw ([#14](https://github.com/fredimachado/berthy/pull/14))\n\n"
	if got := Render("v0.1.0", "", prs, nil); got != want {
		t.Fatalf("fallback mismatch\ngot:\n%s\nwant:\n%s", got, want)
	}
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
