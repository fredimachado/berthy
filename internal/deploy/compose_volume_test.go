package deploy

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"berthy/internal/engine"
)

// composeOwned is the labels Compose v5.5.1 writes on a volume it creates for project shop-test-db (create.go
// prepareVolumes and createVolume), with the user's labels added.
func composeOwned(user map[string]string) map[string]string {
	labels := map[string]string{
		"com.docker.compose.config-hash": "f51d0a62a4c543a5945de1af4bcae0449a55b87eb6b72e4a7bc288414f2da8c3",
		"com.docker.compose.project":     "shop-test-db",
		"com.docker.compose.version":     "5.5.1",
		"com.docker.compose.volume":      "data",
	}
	for k, v := range user {
		labels[k] = v
	}
	return labels
}

func TestComposeVolumeDiverged(t *testing.T) {
	weekly := map[string]string{"backup.retention": "weekly"}
	for _, tc := range []struct {
		name string
		want composeConfigVolume
		live engine.VolumeInfo
		diff bool
	}{
		{"same labels", composeConfigVolume{Labels: weekly}, engine.VolumeInfo{Driver: "local", Labels: composeOwned(weekly)}, false},
		{"label value changed", composeConfigVolume{Labels: map[string]string{"backup.retention": "daily"}}, engine.VolumeInfo{Driver: "local", Labels: composeOwned(weekly)}, true},
		{"label added", composeConfigVolume{Labels: map[string]string{"backup.retention": "weekly", "tier": "gold"}}, engine.VolumeInfo{Driver: "local", Labels: composeOwned(weekly)}, true},
		{"label removed", composeConfigVolume{}, engine.VolumeInfo{Driver: "local", Labels: composeOwned(weekly)}, true},
		{"no driver is local", composeConfigVolume{Driver: ""}, engine.VolumeInfo{Driver: "local", Labels: composeOwned(nil)}, false},
		{"driver changed", composeConfigVolume{Driver: "custom"}, engine.VolumeInfo{Driver: "local", Labels: composeOwned(nil)}, true},
		{"driver options changed", composeConfigVolume{DriverOpts: map[string]string{"type": "tmpfs"}}, engine.VolumeInfo{Driver: "local", Options: map[string]string{"type": "none"}, Labels: composeOwned(nil)}, true},
		{"driver options added", composeConfigVolume{DriverOpts: map[string]string{"type": "tmpfs"}}, engine.VolumeInfo{Driver: "local", Labels: composeOwned(nil)}, true},
		{"no options equals empty options", composeConfigVolume{DriverOpts: map[string]string{}}, engine.VolumeInfo{Driver: "local", Options: nil, Labels: composeOwned(nil)}, false},
		{"Compose labels in the file are not compared", composeConfigVolume{Labels: map[string]string{"com.docker.compose.version": "2.38.2"}}, engine.VolumeInfo{Driver: "local", Labels: composeOwned(nil)}, false},
		// A volume Compose did not create carries no config hash, and Compose never compares it: a volume berthy restore
		// created, one made by hand, or one adopted.
		{"restored volume", composeConfigVolume{Labels: weekly}, engine.VolumeInfo{Driver: "local", Labels: map[string]string{"berthy.project": "shop", "berthy.restored-from": "key"}}, false},
		{"volume without labels", composeConfigVolume{Labels: weekly}, engine.VolumeInfo{Driver: "local"}, false},
		{"another project's volume", composeConfigVolume{Labels: map[string]string{"backup.retention": "daily"}}, engine.VolumeInfo{Driver: "local", Labels: func() map[string]string {
			l := composeOwned(weekly)
			l["com.docker.compose.project"] = "other"
			return l
		}()}, false},
	} {
		if got := composeVolumeDiverged("shop-test-db", tc.want, tc.live); got != tc.diff {
			t.Errorf("%s: diverged %v, want %v", tc.name, got, tc.diff)
		}
	}
}

// TestComposeVolumeDollarEscaping: `compose config --format json` writes each literal $ of a label or driver option as
// $$ (Compose v5.5.1 prints "USD $$5" and the key "k$$$$ey" for a volume whose Docker labels are "USD $5" and "k$$ey"),
// so the file's values are unescaped once before they are compared with Docker's.
func TestComposeVolumeDollarEscaping(t *testing.T) {
	for _, tc := range []struct {
		name string
		want composeConfigVolume
		live engine.VolumeInfo
		diff bool
	}{
		{"unchanged literal dollar", composeConfigVolume{Labels: map[string]string{"price": "USD $$5", "k$$$$ey": "two $$$$ dollars"}},
			engine.VolumeInfo{Driver: "local", Labels: composeOwned(map[string]string{"price": "USD $5", "k$$ey": "two $$ dollars"})}, false},
		{"unchanged dollar in a driver option", composeConfigVolume{DriverOpts: map[string]string{"opt$$$$k": "v$$1"}},
			engine.VolumeInfo{Driver: "local", Options: map[string]string{"opt$$k": "v$1"}, Labels: composeOwned(nil)}, false},
		{"two literal dollars become one", composeConfigVolume{Labels: map[string]string{"price": "USD $$5"}},
			engine.VolumeInfo{Driver: "local", Labels: composeOwned(map[string]string{"price": "USD $$5"})}, true},
	} {
		if got := composeVolumeDiverged("shop-test-db", tc.want, tc.live); got != tc.diff {
			t.Errorf("%s: diverged %v, want %v", tc.name, got, tc.diff)
		}
	}
}

// TestComposeVolumePluginDriverTag: Docker reports a managed plugin installed without a tag as NAME:latest, while
// Compose keeps the name the file gives.
func TestComposeVolumePluginDriverTag(t *testing.T) {
	for _, tc := range []struct {
		want, live string
		diff       bool
	}{
		{"rclone", "rclone:latest", false},
		{"rclone:latest", "rclone:latest", false},
		{"rclone", "rclone", false},
		{"registry.example:5000/rclone", "registry.example:5000/rclone:latest", false},
		{"rclone:1.2", "rclone:latest", true},
		{"rclone", "sshfs:latest", true},
		{"rclone", "rclone:1.2", true},
	} {
		got := composeVolumeDiverged("shop-test-db", composeConfigVolume{Driver: tc.want}, engine.VolumeInfo{Driver: tc.live, Labels: composeOwned(nil)})
		if got != tc.diff {
			t.Errorf("driver %q, Docker reports %q: diverged %v, want %v", tc.want, tc.live, got, tc.diff)
		}
	}
}

// TestComposeVolumeConfigurationChangeBlocks: a volume whose configuration differs from the file is a blocker for every
// token and for adoption, and its action stays keep, the only actions older CLIs accept being create and keep.
func TestComposeVolumeConfigurationChangeBlocks(t *testing.T) {
	var cfg composeConfigFile
	if err := json.Unmarshal([]byte(`{"services":{"database":{"image":"alpine:3.20","volumes":[{"type":"volume","source":"data","target":"/data"}]}},"volumes":{"data":{"name":"shop-test-db_data","labels":{"backup.retention":"daily"}},"cache":{"name":"shop-test-db_cache","labels":{"backup.retention":"weekly"}}}}`), &cfg); err != nil {
		t.Fatal(err)
	}
	live := map[string]engine.VolumeInfo{
		"shop-test-db_data":  {Driver: "local", Labels: composeOwned(map[string]string{"backup.retention": "weekly"})},
		"shop-test-db_cache": {Driver: "local", Labels: composeOwned(map[string]string{"backup.retention": "weekly"})},
	}
	want := "volume data keeps its existing configuration: Compose does not change an existing volume, and recreating it would lose its data; restore its driver, options and labels in the file, or give the volume a new name"
	for _, tc := range []struct {
		name         string
		admin, adopt bool
	}{{"deploy token", false, false}, {"admin", true, false}, {"adoption", true, true}} {
		plan := buildComposePlan(composeInputs{Project: "shop-test-db", App: "db", Admin: tc.admin, Adopt: tc.adopt, Config: cfg,
			VolumeExists: map[string]bool{"shop-test-db_data": true, "shop-test-db_cache": true}, Volumes: live})
		if len(plan.Blockers) != 1 || plan.Blockers[0] != want {
			t.Errorf("%s: blockers %q", tc.name, plan.Blockers)
		}
		for _, v := range plan.Volumes {
			if v.Action != "keep" {
				t.Errorf("%s: volume %s action %q, want keep", tc.name, v.Name, v.Action)
			}
		}
	}
}

func TestComposeVolumeBlockerIsAPublicMessage(t *testing.T) {
	for _, key := range []string{"data", "db_data.v2", "a-b"} {
		if msg := composeVolumeBlocker(key); !PublicMessage(msg) {
			t.Errorf("%q is not a public message", msg)
		}
	}
	for _, msg := range []string{
		composeVolumeBlocker("data") + " extra",
		composeVolumeBlocker("bad key"),
		"volume data keeps its existing configuration: backup.retention=weekly",
	} {
		if PublicMessage(msg) {
			t.Errorf("%q is a public message", msg)
		}
	}
}

// TestComposeVolumeConfigurationChangeRefusesDeploy runs two deploys: the first records a release, the second changes
// the volume's label, which Compose would not apply, and is refused before up with the previous release still applied.
func TestComposeVolumeConfigurationChangeRefusesDeploy(t *testing.T) {
	config := func(retention string) string {
		return `{"services":{"database":{"image":"alpine:3.20","volumes":[{"type":"volume","source":"data","target":"/data"}]}},"volumes":{"data":{"name":"shop-test-db_data","labels":{"backup.retention":"` + retention + `"}}}}`
	}
	runner := &fakeCompose{config: config("weekly"), hashes: hashOne}
	docker := newComposeDocker()
	docker.volumeInfo = map[string]engine.VolumeInfo{"shop-test-db_data": {Driver: "local", Labels: composeOwned(map[string]string{"backup.retention": "weekly"})}}
	c, s := composeController(t, runner, docker)
	ctx := context.Background()
	op, _, err := admit(t, c, ctx, Actor{ID: "admin", Admin: true}, composeReq("weekly", composeFileOne, composeApp(false)))
	if err != nil {
		t.Fatal(err)
	}
	if got := waitOperation(t, c, op.ID); got.State != "succeeded" {
		t.Fatalf("first deploy: %s %q", got.State, got.Err)
	}
	before, err := s.Applied(ctx, "db")
	if err != nil {
		t.Fatal(err)
	}
	runner.mu.Lock()
	runner.config = config("daily")
	runner.mu.Unlock()
	op, _, err = admit(t, c, ctx, Actor{ID: "admin", Admin: true}, composeReq("daily", composeFileTwo, composeApp(false)))
	if err != nil {
		t.Fatal(err)
	}
	got := waitOperation(t, c, op.ID)
	if got.State != "failed" || got.Err != composeVolumeBlocker("data") {
		t.Fatalf("changed volume: %s %q", got.State, got.Err)
	}
	if n := runner.upRuns(); n != 1 {
		t.Fatalf("up ran %d times, want only the first deploy's", n)
	}
	after, err := s.Applied(ctx, "db")
	if err != nil || after.ID != before.ID || after.Digest != digestOf(composeFileOne) {
		t.Fatalf("applied release %+v (before %d): %v", after, before.ID, err)
	}
}

// TestComposeVolumeRelativeDeviceUsesTheProjectDirectory: Compose resolves a relative bind device (driver local, o:
// bind, device: ./x) against --project-directory. The plan renders the file in a new staging directory each time, but
// up runs in the project's own directory, which is where the existing volume's device points. Two plans of the same
// file, each in its own staging directory, find the volume unchanged; a device elsewhere is still a change.
func TestComposeVolumeRelativeDeviceUsesTheProjectDirectory(t *testing.T) {
	device := "x"
	runner := &fakeCompose{hashes: hashOne, configIn: func(dir string) string {
		resolved, _ := json.Marshal(filepath.Join(dir, device)) //nolint:errcheck // A string always marshals as JSON.
		return `{"services":{"database":{"image":"alpine:3.20","volumes":[{"type":"volume","source":"data","target":"/data"}]}},"volumes":{"data":{"name":"shop-test-db_data","driver":"local","driver_opts":{"type":"none","o":"bind","device":` + string(resolved) + `}}}}`
	}}
	docker := newComposeDocker()
	c, _ := composeController(t, runner, docker)
	docker.volumeInfo = map[string]engine.VolumeInfo{"shop-test-db_data": {Driver: "local",
		Options: map[string]string{"type": "none", "o": "bind", "device": filepath.Join(c.composeDir("shop-test-db"), "x")}, Labels: composeOwned(nil)}}
	admin := Actor{ID: "admin", Admin: true}
	for i := range 2 {
		plan, err := c.Plan(context.Background(), admin, composeReq("same", composeFileOne, composeApp(false)))
		if err != nil {
			t.Fatal(err)
		}
		if len(plan.Compose.Blockers) != 0 {
			t.Fatalf("unchanged relative device, plan %d: blockers %q", i+1, plan.Compose.Blockers)
		}
	}
	runner.mu.Lock()
	device = "y"
	runner.mu.Unlock()
	plan, err := c.Plan(context.Background(), admin, composeReq("moved", composeFileOne, composeApp(false)))
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Compose.Blockers) != 1 || plan.Compose.Blockers[0] != composeVolumeBlocker("data") {
		t.Fatalf("changed relative device: blockers %q", plan.Compose.Blockers)
	}
}

func TestComposeStagedAtMovesOnlyTheStagingDirectory(t *testing.T) {
	for _, tc := range []struct{ value, want string }{
		{"/srv/compose/.plan-1/x", "/srv/compose/shop-test-db/x"},
		{"/srv/compose/.plan-1", "/srv/compose/shop-test-db"},
		{"/srv/compose/.plan-10/x", "/srv/compose/.plan-10/x"},
		{"/data/x", "/data/x"},
		{"kept in /srv/compose/.plan-1/data and /srv/compose/.plan-1", "kept in /srv/compose/shop-test-db/data and /srv/compose/shop-test-db"},
		{"/srv/compose/.plan-1x and /srv/compose/.plan-1/y", "/srv/compose/.plan-1x and /srv/compose/shop-test-db/y"},
	} {
		values := map[string]string{"o": "bind", "device": tc.value}
		got := composeStagedAt(values, "/srv/compose/.plan-1", "/srv/compose/shop-test-db")
		if got["device"] != tc.want || got["o"] != "bind" || values["device"] != tc.value {
			t.Errorf("value %q: got %v (input now %v), want %q", tc.value, got, values, tc.want)
		}
	}
}

// TestComposeVolumeHomeLabelUsesTheProjectDirectory: the Compose runner sets HOME to the directory of each run, so a
// label such as `location: "${HOME}/data"` renders under the staging directory in a plan and under the project's own
// directory in up, where Docker got it. Two plans of the same file find the volume unchanged; another label that changed
// is still a change.
func TestComposeVolumeHomeLabelUsesTheProjectDirectory(t *testing.T) {
	tier := "gold"
	runner := &fakeCompose{hashes: hashOne, configIn: func(dir string) string {
		labels, _ := json.Marshal(map[string]string{"location": filepath.Join(dir, "data"), "note": "kept in " + dir, "tier": tier}) //nolint:errcheck // A string map always marshals as JSON.
		return `{"services":{"database":{"image":"alpine:3.20","volumes":[{"type":"volume","source":"data","target":"/data"}]}},"volumes":{"data":{"name":"shop-test-db_data","labels":` + string(labels) + `}}}`
	}}
	docker := newComposeDocker()
	c, _ := composeController(t, runner, docker)
	home := c.composeDir("shop-test-db")
	docker.volumeInfo = map[string]engine.VolumeInfo{"shop-test-db_data": {Driver: "local",
		Labels: composeOwned(map[string]string{"location": filepath.Join(home, "data"), "note": "kept in " + home, "tier": "gold"})}}
	for i := range 2 {
		plan, err := c.Plan(context.Background(), Actor{ID: "ci"}, composeReq("same", composeFileOne, composeApp(false)))
		if err != nil {
			t.Fatal(err)
		}
		if len(plan.Compose.Blockers) != 0 {
			t.Fatalf("unchanged ${HOME} label, plan %d: blockers %q", i+1, plan.Compose.Blockers)
		}
	}
	runner.mu.Lock()
	tier = "silver"
	runner.mu.Unlock()
	plan, err := c.Plan(context.Background(), Actor{ID: "ci"}, composeReq("tier", composeFileOne, composeApp(false)))
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Compose.Blockers) != 1 || plan.Compose.Blockers[0] != composeVolumeBlocker("data") {
		t.Fatalf("changed label beside a ${HOME} label: blockers %q", plan.Compose.Blockers)
	}
}
