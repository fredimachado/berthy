package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"berthy/internal/scope"
)

func TestParseFileReadsTwoEnvironmentsOfOneProjectAndOneOfAnother(t *testing.T) {
	d1, d2, d3 := Digest("shop-prod"), Digest("shop-dev"), Digest("blog-prod")
	b := []byte(`{
		"listen": "127.0.0.1:9999",
		"docker_socket": "/var/run/docker.sock",
		"cluster": {"state_dir":"/var/lib/berthy/cluster/state","key_file":"/var/lib/berthy/cluster/key"},
		"environments": [
			{"project":"shop","environment":"prod","state_dir":"/var/lib/berthy/shop-prod","key_file":"/etc/berthy/shop-prod.key","protected":true,"network":"shop-prod","tokens":[{"digest":"` + d1 + `","scope":"admin"}]},
			{"project":"shop","environment":"dev","state_dir":"/var/lib/berthy/shop-dev","key_file":"/etc/berthy/shop-dev.key","network":"shop-dev","tokens":[{"digest":"` + d2 + `","scope":"admin"}]},
			{"project":"blog","environment":"prod","state_dir":"/var/lib/berthy/blog-prod","key_file":"/etc/berthy/blog-prod.key","network":"blog-prod","tokens":[{"digest":"` + d3 + `","scope":"admin"}]}
		]
	}`)
	f, err := ParseFile(b)
	if err != nil {
		t.Fatal(err)
	}
	if f.Listen != "127.0.0.1:9999" || f.DockerSocket != "/var/run/docker.sock" || len(f.Environments) != 3 {
		t.Fatalf("file %+v", f)
	}
	shopProd, shopDev, blogProd := f.Environments[0], f.Environments[1], f.Environments[2]
	if shopProd.Project != "shop" || shopProd.Environment != "prod" || !shopProd.Protected || shopProd.StateDir != "/var/lib/berthy/shop-prod" || shopProd.KeyFile != "/etc/berthy/shop-prod.key" || shopProd.Network != "shop-prod" || len(shopProd.Tokens) != 1 || shopProd.Tokens[0].Digest != d1 {
		t.Errorf("shop/prod %+v", shopProd)
	}
	if shopDev.Project != "shop" || shopDev.Environment != "dev" || shopDev.Protected || shopDev.Network != "shop-dev" {
		t.Errorf("shop/dev %+v", shopDev)
	}
	if blogProd.Project != "blog" || blogProd.Environment != "prod" || blogProd.Network != "blog-prod" {
		t.Errorf("blog/prod %+v", blogProd)
	}
	if err := f.Validate(); err != nil {
		t.Fatalf("valid file refused: %v", err)
	}
}

func TestParseFileRefusesTheLayoutOfAnEarlierRelease(t *testing.T) {
	b := []byte(`{"environment":"lab","listen":"127.0.0.1:9999","docker_socket":"/var/run/docker.sock","tokens":[{"digest":"` + Digest("x") + `","scope":"read"}]}`)
	_, err := ParseFile(b)
	if !errors.Is(err, ErrOldLayout) {
		t.Fatalf("got %v", err)
	}
}

func TestAgentLogSettings(t *testing.T) {
	base, err := json.Marshal(testFile(testHosted("shop", "prod", "shop-prod")))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(base, []byte(`"log_format"`)) || bytes.Contains(base, []byte(`"log_level"`)) {
		t.Fatalf("default settings were written: %s", base)
	}
	for _, tc := range []struct {
		name, settings, refusal string
		json, debug             bool
	}{
		{name: "omitted"},
		{name: "text info", settings: `,"log_format":"text","log_level":"info"`},
		{name: "json debug", settings: `,"log_format":"json","log_level":"debug"`, json: true, debug: true},
		{name: "json default level", settings: `,"log_format":"json"`, json: true},
		{name: "default format debug", settings: `,"log_level":"debug"`, debug: true},
		{name: "invalid format", settings: `,"log_format":"private-unsupported-format"`, refusal: "log_format must be text or json"},
		{name: "invalid level", settings: `,"log_level":"private-unsupported-level"`, refusal: "log_level must be info or debug"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, err := ParseFile([]byte(string(base[:len(base)-1]) + tc.settings + "}"))
			if err != nil {
				t.Fatalf("parse agent file: %v", err)
			}
			err = f.Validate()
			if tc.refusal != "" {
				if err == nil || err.Error() != tc.refusal {
					t.Errorf("validation = %v, want %q", err, tc.refusal)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			logger := f.NewLogger(&output)
			logger.Debug("debug marker")
			logger.Info("info marker")
			lines := strings.Split(strings.TrimSpace(output.String()), "\n")
			want := []string{"info marker"}
			if tc.debug {
				want = []string{"debug marker", "info marker"}
			}
			if len(lines) != len(want) {
				t.Fatalf("log lines %q, want messages %q", lines, want)
			}
			for i, line := range lines {
				if tc.json {
					var record struct {
						Msg string `json:"msg"`
					}
					if err := json.Unmarshal([]byte(line), &record); err != nil || record.Msg != want[i] {
						t.Errorf("JSON line %q, want message %q: %v", line, want[i], err)
					}
				} else if !strings.HasSuffix(line, `msg="`+want[i]+`"`) {
					t.Errorf("text line %q, want message %q", line, want[i])
				}
			}
		})
	}
}

func TestFileValidateRefuses(t *testing.T) {
	shopProd := testHosted("shop", "prod", "shop-prod")
	shopDev := testHosted("shop", "dev", "shop-dev")
	if err := testFile(shopProd, shopDev).Validate(); err != nil {
		t.Fatalf("valid file: %v", err)
	}
	dupPair := testHosted("shop", "prod", "shop-prod-2")
	dupState := shopDev
	dupState.StateDir = shopProd.StateDir
	dupKey := shopDev
	dupKey.KeyFile = shopProd.KeyFile
	dupNet := shopDev
	dupNet.Network = shopProd.Network
	dupDigest := shopDev
	dupDigest.Tokens = []Token{{Digest: shopProd.Tokens[0].Digest, Scope: "admin"}}
	badProject := testHosted("Shop", "prod", "bad-project")
	emptyProject := testHosted("shop", "prod", "empty-project")
	emptyProject.Project = ""
	noState := shopProd
	noState.StateDir = ""
	noKey := shopProd
	noKey.KeyFile = ""
	leadingHyphen := testHosted("shop", "-prod", "leading-hyphen")
	for _, tc := range []struct {
		name string
		file File
	}{
		{"the same pair twice", testFile(shopProd, dupPair)},
		{"shop/prod-eu with shop-prod/eu", testFile(testHosted("shop", "prod-eu", "a"), testHosted("shop-prod", "eu", "b"))},
		{"a state directory twice", testFile(shopProd, dupState)},
		{"a key file twice", testFile(shopProd, dupKey)},
		{"a network twice", testFile(shopProd, dupNet)},
		{"a token digest in two environments", testFile(shopProd, dupDigest)},
		{"an invalid project", testFile(badProject)},
		{"an empty project", testFile(emptyProject)},
		{"no environment", testFile()},
		{"an environment without a state directory", testFile(noState)},
		{"an environment without a key file", testFile(noKey)},
		{"an environment name with a leading hyphen", testFile(leadingHyphen)},
	} {
		if err := tc.file.Validate(); err == nil {
			t.Errorf("%s accepted", tc.name)
		}
	}
}

func TestFileValidateBoundsTheLengthOfProjectAndEnvironment(t *testing.T) {
	project := strings.Repeat("p", 30)
	longest := testHosted(project, strings.Repeat("e", scope.MaxIDLength-31), "longest")
	if err := testFile(longest).Validate(); err != nil {
		t.Fatalf("the longest allowed pair: %v", err)
	}
	tooLong := testHosted(project, strings.Repeat("e", scope.MaxIDLength-30), "too-long")
	err := testFile(tooLong).Validate()
	if err == nil || !strings.Contains(err.Error(), "longer than 59 characters") {
		t.Fatalf("a pair one character too long: %v", err)
	}
}

func TestConfigsCarryTheSharedSettings(t *testing.T) {
	f := File{
		Listen:           "127.0.0.1:9999",
		DockerSocket:     "/var/run/docker.sock",
		CloudflareAPIURL: "http://127.0.0.1:1",
		TelegramAPIURL:   "http://127.0.0.1:2",
		ComposeCommand:   []string{"/opt/compose"},
		ApprovalTTL:      "20m",
		Environments: []Hosted{
			{Project: "shop", Environment: "prod", StateDir: "/s/prod", KeyFile: "/k/prod", Protected: true, Network: "shop-prod", Tokens: []Token{{Digest: Digest("a"), Scope: "admin"}}},
			{Project: "blog", Environment: "dev", StateDir: "/s/dev", KeyFile: "/k/dev", Tokens: []Token{{Digest: Digest("b"), Scope: "read"}}},
		},
	}
	cfgs := f.Configs()
	if len(cfgs) != 2 {
		t.Fatalf("got %d configs", len(cfgs))
	}
	for i, c := range cfgs {
		if c.Listen != f.Listen || c.DockerSocket != f.DockerSocket || c.CloudflareAPIURL != f.CloudflareAPIURL || c.TelegramAPIURL != f.TelegramAPIURL || c.ApprovalTTL != f.ApprovalTTL || len(c.ComposeCommand) != 1 || c.ComposeCommand[0] != "/opt/compose" {
			t.Errorf("config %d missing shared settings: %+v", i, c)
		}
	}
	a, b := cfgs[0], cfgs[1]
	if a.Project != "shop" || a.Environment != "prod" || a.StateDir != "/s/prod" || a.KeyFile != "/k/prod" || !a.Protected || a.Network != "shop-prod" || len(a.Tokens) != 1 || a.Tokens[0].Scope != "admin" {
		t.Errorf("first %+v", a)
	}
	if a.ID() != (scope.ID{Project: "shop", Environment: "prod"}) {
		t.Errorf("first id %+v", a.ID())
	}
	if b.Project != "blog" || b.Environment != "dev" || b.Protected || b.Network != "" || b.ID() != (scope.ID{Project: "blog", Environment: "dev"}) {
		t.Errorf("second %+v id %+v", b, b.ID())
	}
}

func TestConfigProjectIsNotAFileKey(t *testing.T) {
	c := Config{Project: "shop", Environment: "lab", Listen: "127.0.0.1:9999", Tokens: []Token{{Digest: Digest("x"), Scope: "admin"}}}
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(b, &keys); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"Project", "project"} {
		if _, ok := keys[k]; ok {
			t.Fatalf("marshaled %s: %s", k, b)
		}
	}
	body := []byte(`{"environment":"lab","listen":"127.0.0.1:9999","docker_socket":"/var/run/docker.sock","project":"shop","tokens":[{"digest":"` + Digest("x") + `","scope":"admin"}]}`)
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&Config{}); err == nil {
		t.Fatal("project key accepted")
	}
}

func TestParseFileRefusesUnknownKeys(t *testing.T) {
	d := Digest("admin")
	hosted := `{"project":"shop","environment":"prod","state_dir":"/s","key_file":"/k","tokens":[{"digest":"` + d + `","scope":"admin"}]}`
	base := `{"listen":"127.0.0.1:9999","docker_socket":"/var/run/docker.sock","environments":[` + hosted + `]}`
	for _, body := range []string{
		`{"listen":"127.0.0.1:9999","docker_socket":"/var/run/docker.sock","environments":[` + hosted + `],"extra":1}`,
		`{"listen":"127.0.0.1:9999","docker_socket":"/var/run/docker.sock","environments":[{"project":"shop","environment":"prod","state_dir":"/s","key_file":"/k","tokens":[{"digest":"` + d + `","scope":"admin"}],"wat":1}]}`,
		base + `{}`,
	} {
		if _, err := ParseFile([]byte(body)); err == nil {
			t.Errorf("accepted %s", body)
		}
	}
}

func TestParseFileRefusesNonCanonicalKeysAndDuplicates(t *testing.T) {
	d := Digest("admin")
	hosted := `{"project":"shop","environment":"prod","state_dir":"/s","key_file":"/k","tokens":[{"digest":"` + d + `","scope":"admin"}]}`
	base := `{"listen":"127.0.0.1:9999","docker_socket":"/var/run/docker.sock","cluster":{"state_dir":"/c/state","key_file":"/c/key"},`
	for _, tc := range []struct {
		name, body, path string
	}{
		{"capitalized environments", base + `"Environments":[` + hosted + `]}`, `$["Environments"]`},
		{"both environment spellings", base + `"environments":[` + hosted + `],"Environments":[` + hosted + `]}`, `$["Environments"]`},
		{"repeated environments", base + `"environments":[` + hosted + `],"environments":[` + hosted + `]}`, `$["environments"]`},
		{"repeated token key", base + `"environments":[{"project":"shop","environment":"prod","state_dir":"/s","key_file":"/k","tokens":[{"digest":"` + d + `","scope":"admin","scope":"read"}]}]}`, `$["environments"]["tokens"]["scope"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseFile([]byte(tc.body))
			if err == nil || !strings.Contains(err.Error(), tc.path) {
				t.Fatalf("got %v, want path %s", err, tc.path)
			}
		})
	}
	got, err := ParseFile([]byte(base + `"environments":[` + hosted + `]}`))
	if err != nil || got.Listen != "127.0.0.1:9999" || len(got.Environments) != 1 || got.Environments[0].Project != "shop" {
		t.Fatalf("canonical: %+v, %v", got, err)
	}
	_, hasCluster, err := ParseFileWithClusterPresence([]byte(`{"listen":"127.0.0.1:9999","docker_socket":"/var/run/docker.sock","cluster":null,"environments":[` + hosted + `]}`))
	if err != nil || !hasCluster {
		t.Fatalf("cluster null: has=%v err=%v", hasCluster, err)
	}
	_, err = ParseFile([]byte(`{"environment":"lab","listen":"127.0.0.1:9999","docker_socket":"/var/run/docker.sock","tokens":[{"digest":"` + d + `","scope":"read"}]}`))
	if !errors.Is(err, ErrOldLayout) {
		t.Fatalf("old layout: %v", err)
	}
}

func testHosted(project, env, suffix string) Hosted {
	return Hosted{
		Project:     project,
		Environment: env,
		StateDir:    "/var/lib/berthy/" + suffix,
		KeyFile:     "/etc/berthy/" + suffix + ".key",
		Network:     suffix,
		Tokens:      []Token{{Digest: Digest(suffix), Scope: "admin"}},
	}
}

func testFile(envs ...Hosted) File {
	return File{
		Listen:       "127.0.0.1:9999",
		DockerSocket: "/var/run/docker.sock",
		Cluster:      ClusterConfig{StateDir: "/var/lib/berthy/cluster/state", KeyFile: "/var/lib/berthy/cluster/key"},
		Environments: envs,
	}
}

func TestFileValidateRefusesANetworkOver63Characters(t *testing.T) {
	for _, n := range []int{63, 64} {
		f := testFile(testHosted("shop", "prod", strings.Repeat("n", n)))
		err := f.Validate()
		if (err == nil) != (n == 63) {
			t.Errorf("length %d: %v", n, err)
		}
	}
}

func TestFileValidateRefusesOverlappingHostedPaths(t *testing.T) {
	first := testHosted("other", "prod", "other-prod")
	first.StateDir = "/var/lib/berthy/other/state"
	first.KeyFile = "/var/lib/berthy/environments/shop/prod/key.next"
	second := testHosted("shop", "prod", "shop-prod")
	second.StateDir = "/var/lib/berthy/environments/shop/prod/state"
	second.KeyFile = "/var/lib/berthy/environments/shop/prod/key"
	for _, tc := range []struct {
		name string
		a, b Hosted
	}{
		{"rotation next", first, second},
		{"rotation next reversed", second, first},
		{"nested states", Hosted{Project: "a", Environment: "p", StateDir: "/state/a", KeyFile: "/keys/a", Tokens: []Token{{Digest: Digest("a"), Scope: "admin"}}}, Hosted{Project: "b", Environment: "p", StateDir: "/state/a/child", KeyFile: "/keys/b", Tokens: []Token{{Digest: Digest("b"), Scope: "admin"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := testFile(tc.a, tc.b).Validate(); err == nil {
				t.Fatal("overlapping paths accepted")
			}
		})
	}
}
