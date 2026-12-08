package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"kedgr/internal/api"
	"kedgr/internal/deploy"
	"kedgr/internal/manifest"
	"kedgr/internal/session"
	"kedgr/internal/state"
)

type commandPlanRestorer struct{ deploy.VolumeRestorer }

func (commandPlanRestorer) CheckRestoreCommand(_ context.Context, key string) (deploy.RestorePlan, error) {
	return deploy.RestorePlan{Key: key, Backup: "command", App: "api"}, nil
}

func TestEveryBodyAClientSendsIsAccepted(t *testing.T) {
	rows := gateRowsWithOpener(t, false, state.Open)
	fields := map[string]string{"deploy": "image", "rollback": "image", "restart": "roles", "scale": "roles", "exec": "exec", "run": "command", "prune": "roles", "remove": "remove", "destroy": "destroy", "restore": "restore", "apply": "changes", "ingress apply": "ingress", "secret set": "action", "secret delete": "action", "secret import": "action", "secret generate": "action", "secret generate declared": "action", "lock acquire": "action", "lock release": "action", "recovery resolve": "resolved", "cancel": "accepted", "stateful clear": "designated"}
	for kind, row := range rows {
		t.Run(kind, func(t *testing.T) {
			f := row.fixture(t)
			row.setup(f)
			path := row.path
			if strings.Contains(path, "{id}") {
				op, err := f.s.Active(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				path = strings.ReplaceAll(path, "{id}", op.ID)
			}
			var body map[string]any
			if err := json.Unmarshal([]byte(row.sample), &body); err != nil {
				t.Fatal(err)
			}
			body["dry_run"] = true
			var payload any = body
			switch kind {
			case "deploy", "rollback", "restart", "scale", "exec", "run", "prune", "remove", "destroy", "ingress apply":
				payload = &api.DeployRequest{}
			case "lock acquire", "lock release":
				payload = &api.LockRequest{}
			case "cancel", "stateful clear":
				payload = &api.DryRunRequest{}
			case "recovery resolve":
				payload = &api.ResolveRequest{}
			case "restore":
				payload = &api.RestoreRequest{}
			case "apply":
				payload = &api.ApplyRequest{}
			case "secret set", "secret delete":
				payload = &api.SecretRequest{}
			case "secret import":
				payload = &api.SecretImport{}
			case "secret generate":
				payload = &api.SecretGenerate{}
			case "secret generate declared":
				payload = &api.SecretsGenerateDeclared{}
			}
			if payload != nil && reflect.ValueOf(payload).Kind() == reflect.Pointer {
				if err := json.Unmarshal([]byte(row.sample), payload); err != nil || !setDryRun(payload) {
					t.Fatalf("typed request: %v", err)
				}
			}
			encoded, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			w := f.call(row.method, path, apAdminToken, string(encoded))
			var got map[string]json.RawMessage
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || len(got[fields[kind]]) == 0 {
				t.Fatalf("%s: %d %s (want field %q)", kind, w.Code, w.Body.String(), fields[kind])
			}
		})
	}
	// The volume import's upgrade body, as agentclient.OpenHandoffImport sends it.
	t.Run("handoff import", testImportBodyAccepted)
	t.Run("image lookup", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Docker-Content-Digest", apDigest)
			if r.Method == "GET" {
				_, _ = w.Write([]byte(`{"name":"acme/api","tags":["v1"]}`))
			}
		}))
		t.Cleanup(srv.Close)
		host := strings.TrimPrefix(srv.URL, "http://")
		m, err := manifest.DecodeJSON([]byte(strings.Replace(apManifestSource, "ghcr.io/acme/api", host+"/acme/api", 1)))
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(api.ImageLookup{Manifest: *m, App: "api", Tag: "v1"})
		if err != nil {
			t.Fatal(err)
		}
		f := newApprovalFixtureWithOpener(t, false, nil, state.Open)
		w := f.call("POST", "/images/resolve", apAdminToken, string(b))
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"image":`) {
			t.Fatalf("lookup: %d %s", w.Code, w.Body.String())
		}
		b, err = json.Marshal(api.ImageLookup{Manifest: *m, App: "api"})
		if err != nil {
			t.Fatal(err)
		}
		w = f.call("POST", "/images/tags", apAdminToken, string(b))
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"tags":["v1"]`) {
			t.Fatalf("tags: %d %s", w.Code, w.Body.String())
		}
	})
	t.Run("marshaled manifest shapes", func(t *testing.T) {
		input := `{"project":"demo","network":"overlay","apps":{"api":{"kind":"image","image":"ghcr.io/acme/api","roles":{"web":{"volumes":["uploads:/data"]}},"env":{"plain":{"ONE":"1"},"secret":["PASSWORD",{"TOKEN":"API_TOKEN"}],"template":{"URL":"${PASSWORD}"}}}},"destinations":{"offsite":{"type":"s3","endpoint":"http://127.0.0.1:9000","bucket":"bucket","access_key_secret":"ACCESS","secret_key_secret":"SECRET"}},"backups":{"uploads":{"app":"api","volume":"uploads","destination":"offsite","retention":{"keep":2}}}}`
		m, err := manifest.DecodeJSON([]byte(input))
		if err != nil {
			t.Fatal(err)
		}
		f := newApprovalFixtureWithOpener(t, false, nil, state.Open)
		engine1 := gateEngine{}
		f.ctrl.Engine = engine1
		f.ctrl.Hosts = hostOf(engine1)
		for _, name := range []string{"PASSWORD", "API_TOKEN", "ACCESS", "SECRET"} {
			if err := f.s.PutSecret(context.Background(), state.Actor{ID: "human"}, state.SecretInfo{Name: name}, []byte("value")); err != nil {
				t.Fatal(err)
			}
		}
		for _, tc := range []struct {
			path  string
			body  any
			field string
		}{
			{"/deploys", api.DeployRequest{App: "api", Version: apDigest, RequestID: "r", Manifest: *m, DryRun: true}, `"image":`},
			{"/apply", api.ApplyRequest{Manifest: *m, Commit: "c", DryRun: true}, `"changes":`},
		} {
			b, err := json.Marshal(tc.body)
			if err != nil {
				t.Fatal(err)
			}
			w := f.call("POST", tc.path, apAdminToken, string(b))
			if w.Code != 200 || !strings.Contains(w.Body.String(), tc.field) {
				t.Errorf("%s: %d %s", tc.path, w.Code, w.Body.String())
			}
		}
	})
	t.Run("generate with manifest and compose files", func(t *testing.T) {
		m, err := manifest.DecodeJSON([]byte(`{"project":"demo","network":"overlay","apps":{"db":{"kind":"compose","file":"compose.yml","env":{"secret":["DB_PASS"]}}},"secrets":{"DB_PASS":{"generate":{"format":"hex"}}}}`))
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(api.SecretGenerate{Name: "DB_PASS", Manifest: m, ComposeFiles: map[string]string{"db": "volumes: {data: {external: true, name: shared}}"}, DryRun: true})
		if err != nil {
			t.Fatal(err)
		}
		f := newApprovalFixtureWithOpener(t, false, nil, state.Open)
		engine2 := &generateComposeEngine{volumes: map[string]bool{}}
		f.ctrl.Engine = engine2
		f.ctrl.Hosts = hostOf(engine2)
		w := f.call("POST", "/secrets/generate", apAdminToken, string(b))
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"action":"secret generate"`) {
			t.Fatalf("generate: %d %s", w.Code, w.Body.String())
		}
	})
	t.Run("session size", func(t *testing.T) {
		f := newSessionFixtureWithOpener(t, false, state.Open)
		b, err := json.Marshal(session.Request{Kind: "exec", App: "web", Command: []string{"sh"}, TTY: true, Size: &session.Size{Rows: 24, Cols: 80}})
		if err != nil {
			t.Fatal(err)
		}
		conn, _, resp := f.open(apAdminToken, nil, string(b))
		if resp.StatusCode != 101 {
			t.Fatalf("session: %d", resp.StatusCode)
		}
		conn.Close()
	})
	for _, body := range []string{"", `{"reason":"reason"}`} {
		t.Run("reject/"+body, func(t *testing.T) {
			f := newApprovalFixtureWithOpener(t, true, nil, state.Open)
			h := f.hold("POST", "/lock/acquire", apAgentDeploy, `{"message":"x"}`)
			w := f.call("POST", "/approvals/"+h.ID+"/reject", apAdminToken, body)
			if w.Code != 200 || !strings.Contains(w.Body.String(), `"status":"rejected"`) {
				t.Fatalf("reject: %d %s", w.Code, w.Body.String())
			}
		})
	}
	t.Run("token and key requests", func(t *testing.T) {
		f := newApprovalFixtureWithOpener(t, false, nil, state.Open)
		f.makeToken(`{"name":"victim","scope":"read"}`)
		for _, tc := range []struct{ method, path, body, field string }{
			{"POST", "/tokens", `{"name":"other","scope":"read","agent":false,"dry_run":true}`, `"action":"token create"`},
			{"DELETE", "/tokens/victim", `{"dry_run":true}`, `"action":"token revoke"`},
			{"POST", "/key/rotate", `{"dry_run":true}`, `"dry_run":true`},
			{"POST", "/secrets", `{"name":"NEW","value":"v","registry":"","dry_run":false}`, `"ok":true`},
			{"POST", "/secrets", `{"name":"OTHER","value":"v","registry":""}`, `"ok":true`},
		} {
			w := f.call(tc.method, tc.path, apAdminToken, tc.body)
			if w.Code != 200 || !strings.Contains(w.Body.String(), tc.field) {
				t.Errorf("%s %s: %d %s", tc.method, tc.path, w.Code, w.Body.String())
			}
		}
	})
	t.Run("lock release request", func(t *testing.T) {
		row := rows["lock release"]
		f := row.fixture(t)
		row.setup(f)
		b, err := json.Marshal(api.LockRequest{DryRun: true})
		if err != nil {
			t.Fatal(err)
		}
		w := f.call("POST", row.path, apAdminToken, string(b))
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"action":"lock release"`) {
			t.Fatalf("lock: %d %s", w.Code, w.Body.String())
		}
	})
	t.Run("restore command map", func(t *testing.T) {
		row := rows["restore"]
		f := row.fixture(t)
		row.setup(f)
		f.ctrl.Restorer = commandPlanRestorer{f.ctrl.Restorer}
		empty, role := "", "web"
		body := api.RestoreRequest{Key: "backup.gz", App: "api", Service: &empty, Role: &role, Command: []string{"cat"}, Timeout: &empty, DryRun: true, RequestID: "r"}
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		w := f.call("POST", "/restore", apAdminToken, string(b))
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"restore":`) {
			t.Fatalf("restore command: %d %s", w.Code, w.Body.String())
		}
	})
	for _, kind := range []string{"restart", "rollback"} {
		t.Run("tui execute/"+kind, func(t *testing.T) {
			row := rows[kind]
			f := row.fixture(t)
			f.observeTerminal()
			row.setup(f)
			body := map[string]any{"app": "api", "request_id": "r", "dry_run": false}
			if kind == "restart" {
				body["role"] = "web"
			} else {
				body["target_release"] = 1
			}
			b, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			w := f.call("POST", row.path, apAdminToken, string(b))
			var result struct {
				ID string `json:"operation_id"`
			}
			if w.Code != 202 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.ID == "" {
				t.Fatalf("execute: %d %s", w.Code, w.Body.String())
			}
			if stream := f.waitTerminal(result.ID).Body.String(); !strings.Contains(stream, "event: terminal") {
				t.Fatalf("terminal: %s", stream)
			}
		})
	}
	for _, kind := range []string{"restart", "rollback"} {
		t.Run("tui preview/"+kind, func(t *testing.T) {
			row := rows[kind]
			f := row.fixture(t)
			row.setup(f)
			b, err := json.Marshal(map[string]any{"app": "api", "request_id": "r", "dry_run": true})
			if err != nil {
				t.Fatal(err)
			}
			w := f.call("POST", row.path, apAdminToken, string(b))
			if w.Code != 200 || !strings.Contains(w.Body.String(), `"app":"api"`) {
				t.Fatalf("preview: %d %s", w.Code, w.Body.String())
			}
		})
	}
	t.Run("cancel request", func(t *testing.T) {
		f := newApprovalFixtureWithOpener(t, false, nil, state.Open)
		f.observeTerminal()
		id, _ := runningRun(t, f)
		body, err := json.Marshal(api.DryRunRequest{})
		if err != nil {
			t.Fatal(err)
		}
		w := f.call("POST", "/operations/"+id+"/cancel", apAdminToken, string(body))
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"accepted":true`) {
			t.Fatalf("cancel: %d %s", w.Code, w.Body.String())
		}
		f.waitTerminal(id)
	})
}

func TestABodyThatIsNotAnObjectIsRefused(t *testing.T) {
	rows := gateRowsWithOpener(t, false, state.Open)
	base := func(t *testing.T) *approvalFixture { return newApprovalFixtureWithOpener(t, false, nil, state.Open) }
	rows["key rotate"] = gateRow{method: "POST", path: "/key/rotate", fixture: base, setup: func(*approvalFixture) {}, watched: func(f *approvalFixture) string { return string(f.keyBytes()) }}
	rows["token create"] = gateRow{method: "POST", path: "/tokens", fixture: base, setup: func(*approvalFixture) {}, watched: func(f *approvalFixture) string {
		v, err := f.s.Tokens(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(v)
	}}
	rows["token revoke"] = gateRow{method: "DELETE", path: "/tokens/victim", fixture: base, setup: func(f *approvalFixture) { f.makeToken(`{"name":"victim","scope":"read"}`) }, watched: func(f *approvalFixture) string {
		v, err := f.s.Tokens(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(v)
	}}
	for kind, row := range rows {
		for _, body := range []string{"null", "[]", `"x"`, "1"} {
			t.Run(kind+"/"+body, func(t *testing.T) {
				f := row.fixture(t)
				row.setup(f)
				path := row.path
				if strings.Contains(path, "{id}") {
					op, err := f.s.Active(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					path = strings.ReplaceAll(path, "{id}", op.ID)
				}
				before := row.watched(f)
				w := f.call(row.method, path, apAdminToken, body)
				if w.Code != 400 || strings.TrimSpace(w.Body.String()) != `{"code":"bad_request","message":"invalid request"}` {
					t.Errorf("%s: %d %s", body, w.Code, w.Body.String())
				}
				if after := row.watched(f); after != before {
					t.Errorf("%s changed watched state: %q -> %q", body, before, after)
				}
			})
		}
	}
}

func TestAgentLogOmitsRequestSecrets(t *testing.T) {
	const secret = "fixture-agent-log-secret-value"
	const requestMarker = "fixture-agent-log-request-body"
	const unknownKey = "fixture_agent_log_unknown_key"
	const unknownValue = "fixture-agent-log-rejected-value"
	f := newApprovalFixture(t, false, nil)
	engine := &finalReasonEngine{store: f.s, foreign: true}
	f.ctrl.Engine = engine
	f.ctrl.Hosts = hostOf(engine)
	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, nil)).With("project", f.cfg.Project, "environment", f.cfg.Environment)
	f.ctrl.Log = logger
	reports := NewReports(f.cfg, f.s, logger)
	f.ctrl.Observer = reports

	synctest.Test(t, func(t *testing.T) {
		defer func() {
			if err := f.ctrl.Drain(context.Background()); err != nil {
				t.Error(err)
			}
			reports.Wait()
		}()
		if w := f.call("POST", "/secrets", apAdminToken, `{"name":"API_KEY","value":"`+secret+`"}`); w.Code != http.StatusOK {
			t.Fatalf("secret setup failed with status %d", w.Code)
		}
		one := 1
		m := manifest.Manifest{Project: "demo", Network: "overlay", Apps: map[string]manifest.App{"web": {
			Kind: "image", Image: "example/web",
			Env:   manifest.Env{Plain: map[string]string{"NOTE": requestMarker}, Secret: []manifest.SecretVar{{Var: "API_KEY", Secret: "API_KEY"}}},
			Roles: map[string]manifest.Role{"web": {Replicas: &one, Health: &manifest.Health{Test: []string{"CMD", "true"}}}},
		}}}
		body, err := json.Marshal(api.DeployRequest{RequestID: "privacy-check", App: "web", Version: "sha256:" + strings.Repeat("a", 64), Manifest: m})
		if err != nil {
			t.Fatal(err)
		}
		w := f.call("POST", "/deploys", apAdminToken, string(body))
		var accepted struct {
			ID string `json:"operation_id"`
		}
		if w.Code != http.StatusAccepted || json.Unmarshal(w.Body.Bytes(), &accepted) != nil || accepted.ID == "" {
			t.Fatalf("deploy admission failed with status %d", w.Code)
		}
		if err := f.ctrl.Drain(t.Context()); err != nil {
			t.Fatal(err)
		}
		reports.Wait()
		if !bytes.Contains(engine.spec, []byte("API_KEY="+secret)) {
			t.Error("the deploy did not use the fixture secret")
		}
		before := output.Len()
		w = f.call("POST", "/deploys", apAdminToken, `{"`+unknownKey+`":"`+unknownValue+`"}`)
		if w.Code != http.StatusBadRequest || strings.TrimSpace(w.Body.String()) != `{"code":"bad_request","message":"invalid request"}` {
			t.Errorf("malformed request returned status %d, want the standard refusal", w.Code)
		}
		if err := f.ctrl.Drain(t.Context()); err != nil {
			t.Fatal(err)
		}
		reports.Wait()
		if output.Len() != before {
			t.Error("the refused request emitted a log record")
		}
		if !bytes.Contains(output.Bytes(), []byte(`"msg":"operation started"`)) ||
			!bytes.Contains(output.Bytes(), []byte(`"operation_id":"`+accepted.ID+`"`)) {
			t.Error("the capture lacks a lifecycle record for the admitted operation")
		}
		for _, marker := range []struct{ name, value string }{
			{"bearer token", apAdminToken}, {"secret value", secret}, {"request body", requestMarker},
			{"unknown key", unknownKey}, {"rejected value", unknownValue},
		} {
			if strings.Contains(output.String(), marker.value) {
				t.Errorf("the capture contains the %s", marker.name)
			}
		}
	})
}

func TestSetDryRunFindsTheTagNameBeforeTheComma(t *testing.T) {
	a, b := &api.DeployRequest{}, &api.ApplyRequest{}
	c, d, e := &api.SecretImport{}, &api.SecretGenerate{}, &api.SecretsGenerateDeclared{}
	f := &struct {
		DryRun bool `json:"dry_run"`
	}{}
	for _, v := range []any{a, b, c, d, e, f} {
		if !setDryRun(v) {
			t.Errorf("not found in %T", v)
		}
	}
	if !a.DryRun || !b.DryRun || !c.DryRun || !d.DryRun || !e.DryRun || !f.DryRun {
		t.Fatal("field not set")
	}
	for _, initial := range []*bool{nil, new(bool)} {
		v := &struct {
			DryRun *bool `json:"dry_run,omitempty"`
		}{DryRun: initial}
		if !setDryRun(v) || v.DryRun == nil || !*v.DryRun {
			t.Errorf("pointer dry_run not set: %+v", v)
		}
	}
	for _, v := range []any{&struct {
		DryRun bool `json:"dry_runs"`
	}{}, &struct {
		DryRun bool `json:"x,dry_run"` //nolint:staticcheck // The invalid option tests tag-name matching.
	}{}, reflect.New(reflect.StructOf([]reflect.StructField{{Name: "dryRun", PkgPath: "agent", Type: reflect.TypeOf(false), Tag: `json:"dry_run"`}})).Interface()} {
		if setDryRun(v) {
			t.Errorf("matched %T", v)
		}
	}
}

func TestPlanningUsesSharedDryRunTag(t *testing.T) {
	body, err := json.Marshal(api.DryRunRequest{})
	if err != nil {
		t.Fatal(err)
	}
	r := asPlan(httptest.NewRequest("POST", "/", bytes.NewReader(body)))
	var req api.DryRunRequest
	if err := decodeBody(httptest.NewRecorder(), r, &req); err != nil || !req.DryRun {
		t.Fatalf("planning request %+v: %v", req, err)
	}
}

func TestPlanningFailsClosedWithoutDryRun(t *testing.T) {
	r := asPlan(httptest.NewRequest("POST", "/", strings.NewReader(`{}`)))
	if err := decodeBody(httptest.NewRecorder(), r, &struct{}{}); !errors.Is(err, errNoDryRun) {
		t.Fatalf("planning without dry_run: %v", err)
	}
}

type bodyTestListener struct {
	conn net.Conn
	done chan struct{}
	once sync.Once
}

func (l *bodyTestListener) Accept() (net.Conn, error) {
	if l.conn != nil {
		conn := l.conn
		l.conn = nil
		return conn, nil
	}
	<-l.done
	return nil, net.ErrClosed
}
func (l *bodyTestListener) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *bodyTestListener) Addr() net.Addr { return bodyTestAddr("pipe") }

type bodyTestAddr string

func (a bodyTestAddr) Network() string { return string(a) }
func (a bodyTestAddr) String() string  { return string(a) }

func TestRequestBodyDeadline(t *testing.T) {
	for _, tc := range []struct {
		name, token string
		protected   bool
	}{
		{"ordinary", apAdminToken, false},
		{"protected", apAgentAdmin, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newApprovalFixture(t, tc.protected, nil)
			synctest.Test(t, func(t *testing.T) {
				client, peer := net.Pipe()
				listener := &bodyTestListener{conn: peer, done: make(chan struct{})}
				handlerDone := make(chan struct{})
				handlerStarted := make(chan struct{})
				started := false
				server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					close(handlerStarted)
					defer close(handlerDone)
					f.h.ServeHTTP(w, r)
				})}
				served := make(chan error, 1)
				go func() { served <- server.Serve(listener) }()
				type result struct {
					status     int
					body       string
					err        error
					cleanClose bool
				}
				answer := make(chan result, 1)
				go func() {
					_, err := fmt.Fprintf(client, "POST /v1/projects/demo/environments/lab/secrets HTTP/1.1\r\nHost: agent\r\nAuthorization: Bearer %s\r\nContent-Length: 100\r\n\r\n{\"name\":", tc.token)
					if err != nil {
						answer <- result{err: err}
						return
					}
					reader := bufio.NewReader(client)
					if _, err := reader.Peek(1); err != nil {
						answer <- result{err: err, cleanClose: err == io.EOF}
						return
					}
					resp, err := http.ReadResponse(reader, nil)
					if err != nil {
						answer <- result{err: err}
						return
					}
					body, err := io.ReadAll(resp.Body)
					resp.Body.Close()
					answer <- result{status: resp.StatusCode, body: string(body), err: err}
				}()
				defer func() {
					client.Close()
					peer.Close()
					listener.Close()
					<-answer
					<-served
					if started {
						<-handlerDone
					}
				}()
				synctest.Wait()
				select {
				case <-handlerStarted:
					started = true
				default:
					t.Fatal("handler did not start")
				}
				start := time.Now()
				boundaries := make(chan time.Time, 2)
				time.AfterFunc(10*time.Second-time.Nanosecond, func() { boundaries <- time.Now() })
				time.AfterFunc(10*time.Second, func() { boundaries <- time.Now() })
				if at := <-boundaries; !at.Equal(start.Add(10*time.Second - time.Nanosecond)) {
					t.Fatalf("first observation at %v", at)
				}
				synctest.Wait()
				select {
				case got := <-answer:
					answer <- got
					t.Fatalf("request ended before deadline: %+v", got)
				default:
				}
				if at := <-boundaries; !at.Equal(start.Add(10 * time.Second)) {
					t.Fatalf("deadline observation at %v", at)
				}
				synctest.Wait()
				select {
				case got := <-answer:
					answer <- got
					if !got.cleanClose && (got.err != nil || got.status != http.StatusBadRequest || strings.TrimSpace(got.body) != `{"code":"bad_request","message":"invalid request"}`) {
						t.Fatalf("client response: %+v", got)
					}
				default:
					t.Fatal("client still waiting at body deadline")
				}
				if tc.protected {
					rows, err := f.s.Approvals(context.Background(), "", f.now)
					if err != nil || len(rows) != 0 {
						t.Fatalf("approvals: %v, %v", rows, err)
					}
				}
			})
		})
	}
}

type bodyDeadlineWriter struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
}

func (w *bodyDeadlineWriter) SetReadDeadline(deadline time.Time) error {
	w.deadlines = append(w.deadlines, deadline)
	return nil
}

type deadlineObservedReader struct {
	io.Reader
	writer   *bodyDeadlineWriter
	observed time.Time
}

func (r *deadlineObservedReader) Read(p []byte) (int, error) {
	if len(r.writer.deadlines) > 0 {
		r.observed = r.writer.deadlines[len(r.writer.deadlines)-1]
	}
	return r.Reader.Read(p)
}

func TestCompleteBodyClearsReadDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := &bodyDeadlineWriter{ResponseRecorder: httptest.NewRecorder()}
		body := `{"name":"example","value":"secret"}`
		reader := &deadlineObservedReader{Reader: strings.NewReader(body), writer: w}
		r := httptest.NewRequest("POST", "/", reader)
		start := time.Now()
		got, err := readBody(w, r)
		if err != nil {
			t.Fatal(err)
		}
		if !reader.observed.Equal(start.Add(10 * time.Second)) {
			t.Errorf("deadline during read = %v, want %v", reader.observed, start.Add(10*time.Second))
		}
		if len(w.deadlines) != 2 || !w.deadlines[len(w.deadlines)-1].IsZero() {
			t.Errorf("deadline calls = %v, want installed then cleared", w.deadlines)
		}
		replay, err := io.ReadAll(r.Body)
		if err != nil || string(got) != body || string(replay) != body {
			t.Fatalf("body %q replay %q: %v", got, replay, err)
		}
	})
}
