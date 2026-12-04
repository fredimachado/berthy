package manifest

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"berthy/internal/version"
)

func checkReleaseKeyVersions(keys []Key, release string) error {
	if _, ok := version.Compare(release, release); !ok {
		return fmt.Errorf("invalid BERTHY_RELEASE_VERSION %q", release)
	}
	var problems []error
	for _, key := range keys {
		switch key.Since {
		case "unreleased":
			problems = append(problems, fmt.Errorf("%s: Since must name the release being made (%s)", key.Path, release))
		default:
			cmp, ok := version.Compare(key.Since, release)
			if !ok {
				problems = append(problems, fmt.Errorf("%s: invalid Since %q", key.Path, key.Since))
			} else if cmp > 0 {
				problems = append(problems, fmt.Errorf("%s: Since %s is newer than release %s", key.Path, key.Since, release))
			}
		}
	}
	return errors.Join(problems...)
}

func TestReleaseKeyVersions(t *testing.T) {
	release := os.Getenv("BERTHY_RELEASE_VERSION")
	if release == "" {
		t.Skip("BERTHY_RELEASE_VERSION is empty")
	}
	if err := checkReleaseKeyVersions(Keys, release); err != nil {
		t.Fatal(err)
	}
}

func TestCheckReleaseKeyVersions(t *testing.T) {
	t.Setenv("BERTHY_RELEASE_VERSION", "v0.9.0")
	keys := []Key{
		{Path: "project", Since: "0.1.0"},
		{Path: "servers", Since: "0.7.0"},
		{Path: "readiness", Since: "0.9.0"},
	}
	release := os.Getenv("BERTHY_RELEASE_VERSION")
	if err := checkReleaseKeyVersions(keys, release); err != nil {
		t.Fatalf("stamped keys were refused: %v", err)
	}
	t.Run("missing Since", func(t *testing.T) {
		err := checkReleaseKeyVersions([]Key{{Path: "project"}}, release)
		if err == nil || !strings.Contains(err.Error(), `project: invalid Since ""`) {
			t.Errorf("release check returned %v for a key without Since", err)
		}
	})
	keys[2].Since = "unreleased"
	keys = append(keys, Key{Path: "encrypt", Since: "0.9.1"})
	err := checkReleaseKeyVersions(keys, release)
	for _, want := range []string{
		"readiness: Since must name the release being made (v0.9.0)",
		"encrypt: Since 0.9.1 is newer than release v0.9.0",
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("release check returned %v, want %q", err, want)
		}
	}
}
