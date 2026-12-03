// Command relnotes prints release notes for a tag, or previews HEAD when run without a tag.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"berthy/internal/relnotes"
	"berthy/internal/version"
)

func main() {
	notes, err := render(os.Args[1:], os.Getenv("GITHUB_REPOSITORY"))
	if err == nil {
		_, err = fmt.Print(notes)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "relnotes:", err)
		os.Exit(1)
	}
}

var squashPR = regexp.MustCompile(` \(#([1-9][0-9]*)\)$`)

func render(args []string, repo string) (string, error) {
	if len(args) > 1 {
		return "", errors.New("usage: relnotes [tag]")
	}
	if repo == "" {
		return "", errors.New("set GITHUB_REPOSITORY to owner/repo")
	}

	var current string
	target := "HEAD"
	if len(args) == 1 {
		current = args[0]
		if _, ok := version.Compare(current, current); !version.IsRelease(current) || !ok {
			return "", fmt.Errorf("invalid release tag %q", current)
		}
		target = "refs/tags/" + current
	}

	tags, err := output("git", "tag", "--list", "v*")
	if err != nil {
		return "", err
	}
	prev := previousTag(strings.Fields(tags), current)
	if current == "" {
		sha, err := output("git", "rev-parse", "--verify", target)
		if err != nil {
			return "", err
		}
		current = strings.TrimSpace(sha)
	}
	revisions := target
	if prev != "" {
		revisions = "refs/tags/" + prev + ".." + target
	}
	subjects, err := output("git", "log", "--first-parent", "--reverse", "--format=%s", revisions, "--")
	if err != nil {
		return "", err
	}

	var prs []relnotes.PR
	seen := make(map[string]bool)
	for _, subject := range strings.Split(subjects, "\n") {
		match := squashPR.FindStringSubmatch(subject)
		if match == nil || seen[match[1]] {
			continue
		}
		number := match[1]
		body, err := output("gh", "api", "--method", "GET", "repos/"+repo+"/pulls/"+number,
			"--jq", "{number, title, url: .html_url, body}")
		if err != nil {
			return "", fmt.Errorf("read PR #%s: %w", number, err)
		}
		var pr relnotes.PR
		if err := json.Unmarshal([]byte(body), &pr); err != nil {
			return "", fmt.Errorf("decode PR #%s: %w", number, err)
		}
		prs = append(prs, pr)
		seen[number] = true
	}
	return relnotes.Render(current, prev, prs), nil
}

// previousTag includes prereleases in semver order. Without a current tag it finds the highest tag.
func previousTag(tags []string, current string) string {
	var prev string
	for _, tag := range tags {
		if !version.IsRelease(tag) {
			continue
		}
		ceiling := current
		if ceiling == "" {
			ceiling = tag
		}
		if cmp, ok := version.Compare(tag, ceiling); !ok || current != "" && cmp >= 0 {
			continue
		}
		if cmp, _ := version.Compare(tag, prev); prev == "" || cmp > 0 {
			prev = tag
		}
	}
	return prev
}

func output(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) > 0 {
			return "", fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(string(exit.Stderr)))
		}
		return "", fmt.Errorf("%s: %w", name, err)
	}
	return string(out), nil
}
