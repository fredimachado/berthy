package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"

	"berthy/internal/agent"
)

type clusterSetupServer struct {
	*agentFake
	stateDir string
	probe    string
}

func (r clusterSetupServer) Run(ctx context.Context, script string, stdin io.Reader) (Result, error) {
	res, err := r.agentFake.Run(ctx, script, stdin)
	if strings.Contains(script, "# hosted path probe") && strings.Contains(script, shellQuote(r.stateDir)) {
		return Result{Stdout: []byte(r.probe)}, nil
	}
	return res, err
}

const missingClusterError = "/etc/berthy/agent.json is not a valid agent configuration: cluster needs state_dir and key_file"

func editConfigJSON(t *testing.T, raw string, edit func(map[string]json.RawMessage)) string {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		t.Fatal(err)
	}
	edit(fields)
	b, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

func configWithoutCluster(t *testing.T, raw string) string {
	t.Helper()
	return editConfigJSON(t, raw, func(fields map[string]json.RawMessage) { delete(fields, "cluster") })
}

func TestSetupStagesMissingClusterOnce(t *testing.T) {
	const clusterDir, clusterKey = "/var/lib/berthy/cluster/state", "/var/lib/berthy/cluster/key"
	exe := elfFile(t, emX86)
	fixture := setUpAgent(t, exe)
	original := configWithoutCluster(t, fixture.config)
	want, err := agent.ParseFile([]byte(original))
	if err != nil {
		t.Fatal(err)
	}
	want.Cluster = agent.ClusterConfig{StateDir: clusterDir, KeyFile: clusterKey}
	wantJSON, err := marshalConfig(want)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("dry run", func(t *testing.T) {
		server := clusterSetupServer{agentFake: setUpAgent(t, exe), stateDir: clusterDir}
		server.config = original
		got, ok := runSteps(agentSession(t, server, exe, true, nil))
		if !ok || stepOf(t, got, "config").Status != StatusWouldChange || server.ran("cat > "+configPath+".new") {
			t.Fatalf("dry run did not report the migration without staging it: %s", statuses(got))
		}
	})
	t.Run("install and rerun", func(t *testing.T) {
		server := clusterSetupServer{agentFake: fixture, stateDir: clusterDir}
		server.config = original
		s := agentSession(t, server, exe, false, nil)
		got, ok := runSteps(s)
		if !ok || stepOf(t, got, "config").Status != StatusChanged {
			t.Fatalf("setup did not stage the migration: %s", statuses(got))
		}
		if !bytes.Equal(s.existingRaw, []byte(original)) {
			t.Fatal("setup did not retain the exact original config")
		}
		key := stepOf(t, got, "key")
		if key.Status != StatusChanged || !strings.Contains(key.Detail, "prepared the cluster state directory and key") {
			t.Errorf("key step = %s, %q, want changed with cluster preparation", key.Status, key.Detail)
		}
		upload := slices.IndexFunc(server.calls, func(c call) bool {
			return strings.Contains(c.script, "cat > "+configPath+".new")
		})
		if upload < 0 {
			t.Fatal("setup did not upload the staged config")
		}
		beforeUpload := server.calls[:upload]
		if !slices.ContainsFunc(beforeUpload, func(c call) bool {
			return strings.Contains(c.script, "install -d -o berthy -g berthy -m 0700 "+shellQuote(clusterDir))
		}) {
			t.Error("setup did not create the cluster state directory before uploading the config")
		}
		if !slices.ContainsFunc(beforeUpload, func(c call) bool {
			return strings.Contains(c.script, "head -c 32 /dev/urandom") &&
				strings.Contains(c.script, "mv -f \"$tmp\" "+shellQuote(clusterKey))
		}) {
			t.Error("setup did not generate the cluster key before uploading the config")
		}
		staged := server.calls[upload].stdin
		file, err := agent.ParseFile(staged)
		if err != nil {
			t.Fatal(err)
		}
		if err := file.Validate(); err != nil {
			t.Fatal(err)
		}
		stagedJSON, err := marshalConfig(file)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(stagedJSON, wantJSON) {
			t.Fatal("staged config differs from the original config plus default cluster paths")
		}
		installed := clusterSetupServer{agentFake: setUpAgent(t, exe), stateDir: clusterDir,
			probe: "state_dir_stat=" + wantPrivateDir + "\nstate_db=yes\nkey_stat=32 " + wantPrivate + "\nparent_0=" + wantPrivateDir + "\n"}
		installed.config = string(staged)
		got, ok = runSteps(agentSession(t, installed, exe, false, nil))
		if !ok || stepOf(t, got, "config").Status != StatusOK || installed.ran("cat > "+configPath+".new") {
			t.Fatalf("setup staged the config again: %s", statuses(got))
		}
	})
}

func TestSetClusterSecretRefusesMissingCluster(t *testing.T) {
	server := setUpAgent(t, elfFile(t, emX86))
	server.config = configWithoutCluster(t, server.config)
	err := SetClusterSecret(context.Background(), server, "TELEGRAM_TOKEN", []byte("fixture-value"))
	if err == nil || err.Error() != missingClusterError || !server.ran("cat "+configPath) {
		t.Fatalf("credential write returned %v, want live config refusal", err)
	}
	if server.ran("systemctl stop berthy") {
		t.Fatal("credential write sent a service stop command")
	}
}

func TestSetupKeepsOneIndependentClusterKey(t *testing.T) {
	const clusterDir, clusterKey = "/var/lib/berthy/cluster/state", "/var/lib/berthy/cluster/key"
	exe := elfFile(t, emX86)
	server := clusterSetupServer{agentFake: freshAgentServer(t), stateDir: clusterDir}
	local := keyBytes()
	s := agentSession(t, server, exe, false, func(o *Options) {
		o.KeyFile = writeKey(t, local)
	})
	got, ok := runSteps(s)
	if !ok {
		t.Fatalf("fresh setup = %s", statuses(got))
	}
	gen, found := server.find("mv -f \"$tmp\" " + shellQuote(clusterKey))
	if !found || len(gen.stdin) != 0 || !strings.Contains(gen.script, "head -c 32 /dev/urandom") || !strings.Contains(gen.script, "chmod 0600") {
		t.Error("setup did not independently generate a private server key")
	}
	if upload, found := server.find("cat > \"$tmp\""); !found || !bytes.Equal(upload.stdin, local) || !strings.Contains(upload.script, shellQuote(keyPath)) {
		t.Error("--key-file did not upload the environment key on stdin")
	}
	if s.KeyFile() != keyPath {
		t.Fatal("key handover did not select the environment key")
	}
	cfg, found := server.find("cat > " + configPath + ".new")
	var file struct {
		Cluster struct {
			State string `json:"state_dir"`
			Key   string `json:"key_file"`
		} `json:"cluster"`
	}
	if !found || json.Unmarshal(cfg.stdin, &file) != nil || file.Cluster.State != clusterDir || file.Cluster.Key != clusterKey {
		t.Fatalf("configured cluster paths = %+v", file.Cluster)
	}

	installed := setUpAgent(t, exe)
	installed.config = strings.ReplaceAll(string(cfg.stdin), "/var/lib/berthy/cluster/", "/var/lib/berthy/server-alerts/")
	server = clusterSetupServer{agentFake: installed, stateDir: "/var/lib/berthy/server-alerts/state",
		probe: "state_dir_stat=" + wantPrivateDir + "\nstate_db=yes\nkey_stat=32 " + wantPrivate + "\nparent_0=" + wantPrivateDir + "\n"}
	s = agentSession(t, server, exe, false, nil)
	got, ok = runSteps(s)
	if !ok || stepOf(t, got, "key").Status != StatusOK || stepOf(t, got, "config").Status != StatusOK ||
		!server.ran("s="+shellQuote(server.stateDir)) || server.ran("head -c 32 /dev/urandom") {
		t.Fatalf("rerun did not preserve custom cluster paths and key: %s", statuses(got))
	}
}

func TestSetupDoesNotCreateAKeyOverExistingClusterState(t *testing.T) {
	exe := elfFile(t, emX86)
	server := clusterSetupServer{agentFake: setUpAgent(t, exe), stateDir: "/var/lib/berthy/cluster/state", probe: "state_db=yes\n"}
	s := agentSession(t, server, exe, false, nil)
	got, ok := runSteps(s)
	key := stepOf(t, got, "key")
	if ok || key.Status != StatusFailed || !strings.Contains(key.Detail, "restore the matching cluster key") {
		t.Fatalf("key step = %+v, want recovery error", key)
	}
	if server.ran("head -c 32 /dev/urandom") || server.ran("cat > "+configPath+".new") {
		t.Fatal("setup prepared new state configuration despite the missing cluster key")
	}
}
