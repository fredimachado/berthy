package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestReleaseAPI(t *testing.T) {
	root := filepath.Join("..", "api", "testdata", "releases")
	dirs, err := os.ReadDir(root)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read release corpus: %v", err)
	}
	tags := []string{"v0.8.0"}
	for _, dir := range dirs {
		if dir.IsDir() && dir.Name() != "v0.8.0" {
			tags = append(tags, dir.Name())
		}
	}
	for _, tag := range tags {
		t.Run(tag, func(t *testing.T) {
			t.Run("provenance", func(t *testing.T) {
				path := filepath.Join(root, tag)
				data, err := os.ReadFile(filepath.Join(path, "source.json"))
				if err != nil {
					t.Fatal(err)
				}
				var source releaseSource
				if err := json.Unmarshal(data, &source); err != nil {
					t.Fatal(err)
				}
				if source.Tag != tag || len(source.Commit) != 40 || (tag == "v0.8.0" && source.Commit != "2cee3440fa4f4f29dbb970dd398843ba64bc133d") {
					t.Fatalf("invalid source: %+v", source)
				}
				expected := map[string]bool{"cli-deploy.golden": false, "agent-accepted.golden": false, "agent-events.golden": false, "agent-operation.golden": false, "agent-held.golden": false, "agent-bad-request.golden": false, "agent-forbidden.golden": false}
				for _, a := range source.Artifacts {
					seen, ok := expected[a.File]
					if !ok || seen || a.Method == "" || a.Route == "" || (a.File == "cli-deploy.golden" && (a.Producer != "cli" || a.Status != 0)) || (a.File != "cli-deploy.golden" && (a.Producer != "agent" || a.Status == 0)) {
						t.Fatalf("invalid artifact: %+v", a)
					}
					expected[a.File] = true
					body, err := os.ReadFile(filepath.Join(path, a.File))
					if err != nil || len(body) == 0 {
						t.Fatalf("body %s: %v", a.File, err)
					}
				}
				entries, err := os.ReadDir(path)
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range entries {
					if filepath.Ext(entry.Name()) == ".golden" {
						if _, ok := expected[entry.Name()]; !ok {
							t.Errorf("unrecorded body %s", entry.Name())
						}
					}
				}
				for name, seen := range expected {
					if !seen {
						t.Errorf("missing artifact %s", name)
					}
				}
			})
			for _, tc := range []struct {
				name string
				run  func(*testing.T, string)
			}{
				{"agent-admission", releaseAdmission},
				{"cli-deploy", releaseCLIDeploy},
				{"operation-events", releaseOperationEvents},
				{"approval-plan", releaseApprovalPlan},
				{"public-errors", releasePublicErrors},
			} {
				t.Run(tc.name, func(t *testing.T) { tc.run(t, filepath.Join(root, tag)) })
			}
		})
	}
}
