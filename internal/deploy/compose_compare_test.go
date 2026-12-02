package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"berthy/internal/engine"

	"github.com/containerd/platforms"
)

// keptComposeContainer is a running container of a stateful app's service that matches the fake configuration in every
// way Compose compares: the config hash, the image label the fake image content gives, and configOne's named volume
// for the database service.
func keptComposeContainer(id, service, hash string) engine.ComposeContainer {
	ctr := engine.ComposeContainer{ID: id, Service: service, ConfigHash: hash, State: "running", ImageLabel: "image"}
	if service == "database" {
		ctr.Volumes = []string{"shop-test-db_data"}
	}
	return ctr
}

// configScale is configOne with a sidecar service whose scale the test sets.
func configScale(scale string) string {
	return `{"services":{"database":{"image":"alpine:3.20","volumes":[{"type":"volume","source":"data","target":"/data"}]},"sidecar":{"image":"alpine:3.20",` + scale + `}},"volumes":{"data":{"name":"shop-test-db_data"}}}`
}

const hashScale = "database hash-0000000000000001\nsidecar hash-0000000000000002\n"

func TestGuardedPlanRefusesAScaleDown(t *testing.T) {
	const want = "stateful app db would scale sidecar down from 2 to 1 containers; deploy with --allow-recreate and an admin token"
	for _, scale := range []string{`"scale":1`, `"deploy":{"replicas":1}`} {
		t.Run(scale, func(t *testing.T) {
			docker := newComposeDocker(keptComposeContainer("c1", "database", "hash-0000000000000001"),
				keptComposeContainer("s1", "sidecar", "hash-0000000000000002"), keptComposeContainer("s2", "sidecar", "hash-0000000000000002"))
			runner := &fakeCompose{config: configScale(scale), hashes: hashScale}
			c, s := composeController(t, runner, docker)
			ctx := context.Background()
			plan, err := c.Plan(ctx, Actor{ID: "ci"}, composeReq("dry", composeFileOne, composeApp(true)))
			if err != nil || plan.Compose == nil || !contains(plan.Compose.Blockers, want) {
				t.Fatalf("dry run %+v: %v", plan.Compose, err)
			}
			got := deployCompose(t, c, Actor{ID: "ci"}, composeReq("down", composeFileOne, composeApp(true)))
			if got.State != "failed" || got.Err != want {
				t.Fatalf("operation %s %q", got.State, got.Err)
			}
			if runner.upRuns() != 0 {
				t.Fatal("a refused scale-down ran up")
			}
			if _, err = s.Applied(ctx, "db"); err == nil {
				t.Fatal("a refused scale-down recorded a release")
			}
			req := composeReq("admin", composeFileOne, composeApp(true))
			req.AllowRecreate = true
			if got = deployCompose(t, c, Actor{ID: "admin", Admin: true}, req); got.State != "succeeded" {
				t.Fatalf("admin scale-down %s: %s", got.State, got.Err)
			}
			if strings.Join(runner.upArgs, " ") != "up -d --remove-orphans" {
				t.Fatalf("admin up args %v", runner.upArgs)
			}
		})
	}
	// deploy.replicas keeps both containers, so nothing is scaled down.
	docker := newComposeDocker(keptComposeContainer("c1", "database", "hash-0000000000000001"),
		keptComposeContainer("s1", "sidecar", "hash-0000000000000002"), keptComposeContainer("s2", "sidecar", "hash-0000000000000002"))
	c, _ := composeController(t, &fakeCompose{config: configScale(`"deploy":{"replicas":2}`), hashes: hashScale}, docker)
	plan, err := c.Plan(context.Background(), Actor{ID: "ci"}, composeReq("two", composeFileOne, composeApp(true)))
	if err != nil || plan.Compose == nil || len(plan.Compose.Blockers) != 0 {
		t.Fatalf("two replicas kept: %+v: %v", plan.Compose, err)
	}
}

func TestComposeDryRunRefusesAMalformedPlatformPin(t *testing.T) {
	docker := newComposeDocker()
	docker.imageContent = func(ref string) (engine.ImageContent, error) {
		if ref == "postgres:16" {
			return engine.ImageContent{ID: "sha256:pg", OS: "linux", Architecture: "amd64"}, nil
		}
		return engine.ImageContent{}, &engine.StatusError{Code: 404}
	}
	runner := &fakeCompose{config: `{"services":{"database":{"image":"postgres:16","platform":"linux/amd64/"}}}`, hashes: hashOne}
	c, _ := composeController(t, runner, docker)
	if _, err := c.Plan(context.Background(), Actor{ID: "ci"}, composeReq("dry", composeFileOne, composeApp(true))); !errors.Is(err, errComposeConfig) {
		t.Fatalf("dry run with a malformed platform: %v, want %q", err, errComposeConfig)
	}
	got := deployCompose(t, c, Actor{ID: "ci"}, composeReq("pin", composeFileOne, composeApp(true)))
	if got.State != "failed" || got.Err != string(errComposeConfig) {
		t.Fatalf("operation %s %q", got.State, got.Err)
	}
	if runner.upRuns() != 0 {
		t.Fatal("a malformed platform pin ran up")
	}
}

func TestComposeContentDigestFollowsCompose(t *testing.T) {
	amd64 := platforms.Only(platforms.MustParse("linux/amd64"))
	image := func(id, arch string, available bool) engine.ImageManifest {
		return engine.ImageManifest{ID: id, Kind: "image", Available: available, Platform: &engine.Platform{OS: "linux", Architecture: arch}}
	}
	attestation := engine.ImageManifest{ID: "sha256:att", Kind: "attestation", Available: true}
	for _, tc := range []struct {
		name          string
		img           engine.ImageContent
		want          string
		wantSatisfied bool
	}{
		{"index with an attestation first", engine.ImageContent{ID: "sha256:index", Manifests: []engine.ImageManifest{attestation, image("sha256:amd", "amd64", true)}}, "sha256:amd", true},
		{"a lone available other platform", engine.ImageContent{ID: "sha256:index", Manifests: []engine.ImageManifest{image("sha256:arm", "arm64", true), image("sha256:s390", "s390x", false)}}, "sha256:arm", false},
		{"two available other platforms", engine.ImageContent{ID: "sha256:index", Manifests: []engine.ImageManifest{image("sha256:arm", "arm64", true), image("sha256:s390", "s390x", true)}}, "sha256:index", false},
		{"a lone manifest without image data", engine.ImageContent{ID: "sha256:index", OS: "linux", Architecture: "amd64", Manifests: []engine.ImageManifest{{ID: "sha256:local", Kind: "image", Available: true}}}, "sha256:local", true},
		{"an attestation is not an image manifest", engine.ImageContent{ID: "sha256:index", Manifests: []engine.ImageManifest{attestation, image("sha256:arm", "arm64", true)}}, "sha256:arm", false},
		{"an unavailable match is skipped", engine.ImageContent{ID: "sha256:index", Manifests: []engine.ImageManifest{image("sha256:amd", "amd64", false), image("sha256:arm", "arm64", true)}}, "sha256:arm", false},
	} {
		if got, ok := contentDigestFor(tc.img, amd64, true); got != tc.want || ok != tc.wantSatisfied {
			t.Errorf("%s: (%s, %v), want (%s, %v)", tc.name, got, ok, tc.want, tc.wantSatisfied)
		}
	}
	flat := engine.ImageContent{ID: "sha256:flat", OS: "linux", Architecture: "arm64"}
	if got, ok := contentDigestFor(flat, amd64, false); got != "sha256:flat" || !ok {
		t.Errorf("manifest-less host default: (%s, %v), want the ID, satisfied", got, ok)
	}
	if got, ok, err := composeContentDigest(flat, "linux/amd64"); got != "sha256:flat" || ok || err != nil {
		t.Errorf("manifest-less pin of another platform: (%s, %v, %v), want the ID, unsatisfied", got, ok, err)
	}
	both := engine.ImageContent{ID: "sha256:index", Manifests: []engine.ImageManifest{image("sha256:amd", "amd64", true), image("sha256:arm", "arm64", true)}}
	if got, err := composeServiceImageDigest(both, "linux/arm64"); got != "sha256:arm" || err != nil {
		t.Errorf("pinned arm64: %s %v, want the arm64 manifest", got, err)
	}
	// Without the arm64 content the pin is not satisfied, so the host default decides. Whatever the host, the lone
	// available manifest is that default here.
	amdOnly := engine.ImageContent{ID: "sha256:index", Manifests: []engine.ImageManifest{image("sha256:amd", "amd64", true), image("sha256:arm", "arm64", false)}}
	if got, err := composeServiceImageDigest(amdOnly, "linux/arm64"); got != "sha256:amd" || err != nil {
		t.Errorf("unsatisfied pin: %s %v, want the host default", got, err)
	}
	if _, _, err := composeContentDigest(both, "linux/amd64/"); err == nil {
		t.Error("a malformed platform was accepted")
	}
	if _, err := composeServiceImageDigest(both, "linux/amd64/"); err == nil {
		t.Error("a malformed platform pin was accepted for a service")
	}
}

// compareConfig is a stateful service with a named volume, an image volume and the default network, as
// compose config --format json prints it.
const compareConfig = `{"services":{"database":{"image":"alpine:3.20","networks":{"default":null},"volumes":[{"type":"volume","source":"data","target":"/data"},{"type":"image","source":"seed:1","target":"/seed"}]}},` +
	`"volumes":{"data":{"name":"shop-test-db_data"}},"networks":{"default":{"name":"shop-test-db_default"}}}`

// expectedFrom works out the expectations of every service of a configuration with composeExpectedFor.
func expectedFrom(t *testing.T, cfg composeConfigFile, contents map[string]engine.ImageContent, networkIDs map[string]string) map[string]composeExpected {
	t.Helper()
	out := map[string]composeExpected{}
	for name, svc := range cfg.Services {
		w, err := composeExpectedFor(svc, cfg, contents, networkIDs)
		if err != nil {
			t.Fatal(err)
		}
		out[name] = w
	}
	return out
}

func parseConfig(t *testing.T, raw string) composeConfigFile {
	t.Helper()
	var cfg composeConfigFile
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// compareContents and compareNetworks are what Docker reports for compareConfig.
var (
	compareContents = map[string]engine.ImageContent{"alpine:3.20": {ID: "sha256:alpine"}, "seed:1": {ID: "sha256:seed"}}
	compareNetworks = map[string]string{"default": "net-1"}
)

// compareMatching is a running container that matches compareConfig in every way Compose compares.
func compareMatching() engine.ComposeContainer {
	return engine.ComposeContainer{ID: "c1", Service: "database", ConfigHash: "hash-0000000000000001", State: "running", ImageLabel: "sha256:alpine",
		ImageVolumeLabel: "/seed=sha256:seed", Volumes: []string{"shop-test-db_data"}, Networks: []string{"net-1"}}
}

const (
	anonymousConfig = `{"services":{"database":{"image":"alpine:3.20","volumes":[{"type":"volume","target":"/anon"}]}}}`
	buildOnlyConfig = `{"services":{"database":{"build":{"context":"."}}}}`
)

func TestBuildComposePlanSeesWhatComposeRecreatesFor(t *testing.T) {
	renamed := strings.Replace(compareConfig, `"name":"shop-test-db_data"`, `"name":"shop-data2"`, 1)
	for _, tc := range []struct {
		name   string
		config string
		edit   func(*engine.ComposeContainer)
		want   string
	}{
		{"everything matches", compareConfig, func(*engine.ComposeContainer) {}, "keep"},
		{"another image", compareConfig, func(c *engine.ComposeContainer) { c.ImageLabel = "sha256:old" }, "recreate"},
		{"another image volume", compareConfig, func(c *engine.ComposeContainer) { c.ImageVolumeLabel = "/seed=sha256:old" }, "recreate"},
		{"a renamed volume", renamed, func(*engine.ComposeContainer) {}, "recreate"},
		{"running without the network", compareConfig, func(c *engine.ComposeContainer) { c.Networks = nil }, "recreate"},
		{"exited without the network", compareConfig, func(c *engine.ComposeContainer) { c.Networks, c.State = nil, "exited" }, "keep"},
		{"an anonymous volume", anonymousConfig, func(c *engine.ComposeContainer) {
			c.Volumes, c.ImageVolumeLabel, c.Networks = []string{"3f2a9c0d1e"}, "", nil
		}, "keep"},
		{"a build-only service", buildOnlyConfig, func(c *engine.ComposeContainer) {
			c.ImageLabel, c.ImageVolumeLabel, c.Volumes, c.Networks = "", "", nil, nil
		}, "keep"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := parseConfig(t, tc.config)
			ctr := compareMatching()
			tc.edit(&ctr)
			plan := buildComposePlan(composeInputs{Project: "shop-test-db", App: "db", Stateful: true, Admin: true, Config: cfg,
				Hashes: map[string]string{"database": ctr.ConfigHash}, Containers: []engine.ComposeContainer{ctr}, Expected: expectedFrom(t, cfg, compareContents, compareNetworks)})
			if len(plan.Services) != 1 || plan.Services[0].Action != tc.want {
				t.Fatalf("services %+v, want %s", plan.Services, tc.want)
			}
			if recreating := contains(plan.Blockers, statefulBlocker("db", "database", "recreate")); recreating != (tc.want == "recreate") {
				t.Fatalf("blockers %q", plan.Blockers)
			}
			if tc.config == buildOnlyConfig && !contains(plan.Blockers, buildBlocker("database")) {
				t.Fatalf("a build-only service lost its build blocker: %q", plan.Blockers)
			}
		})
	}
	// Without expectations, as for an app that is not stateful, only the hash is compared.
	cfg := parseConfig(t, compareConfig)
	old := compareMatching()
	old.ImageLabel, old.Networks = "sha256:old", nil
	plan := buildComposePlan(composeInputs{Project: "shop-test-db", App: "db", Admin: true, Config: cfg, Hashes: map[string]string{"database": old.ConfigHash}, Containers: []engine.ComposeContainer{old}})
	if plan.Services[0].Action != "keep" {
		t.Fatalf("without expectations: %+v", plan.Services)
	}
}

func TestStatefulScaleBlockerIsPublic(t *testing.T) {
	if !PublicMessage(statefulScaleBlocker("db", "sidecar", 2, 1)) {
		t.Fatal("the scale-down refusal is not public")
	}
	if PublicMessage(statefulScaleBlocker("db", "sidecar", 1234567, 1)) {
		t.Fatal("a seven-digit count is public")
	}
}
