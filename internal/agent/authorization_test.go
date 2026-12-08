package agent

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"kedgr/internal/api"
	"kedgr/internal/manifest"
)

// untouchedEngine is an engine no test may reach: every call dereferences a nil interface and panics, which fails the test.
type untouchedEngine struct{ deployEngineHost }

// callers are the fixture's tokens with what POST authorization reports about each.
var callers = []struct {
	name, token string
	caller      api.CallerInfo
}{
	{"read", apReadToken, api.CallerInfo{Scope: "read"}},
	{"deploy", apDeployToken, api.CallerInfo{Scope: "deploy"}},
	{"admin", apAdminToken, api.CallerInfo{Scope: "admin"}},
	{"agent read", apAgentRead, api.CallerInfo{Scope: "read", Agent: true}},
	{"agent deploy", apAgentDeploy, api.CallerInfo{Scope: "deploy", Agent: true}},
	{"agent admin", apAgentAdmin, api.CallerInfo{Scope: "admin", Agent: true}},
}

func callerOfToken(t *testing.T, token string) api.CallerInfo {
	t.Helper()
	for _, c := range callers {
		if c.token == token {
			return c.caller
		}
	}
	t.Fatalf("no caller for token %s", token[:16])
	return api.CallerInfo{}
}

// answerBody is the exact body of a 200 answer to POST authorization.
func answerBody(t *testing.T, decision, reason string, caller api.CallerInfo) string {
	t.Helper()
	return string(mustJSON(t, api.AuthorizationAnswer{Decision: decision, Reason: reason, Caller: caller})) + "\n"
}

// realDeployBody is a POST deploys body with the given option and manifest protection.
func realDeployBody(t *testing.T, allowRecreate, manifestProtected bool) string {
	t.Helper()
	m, err := manifest.DecodeJSON([]byte(apManifestSource))
	if err != nil {
		t.Fatal(err)
	}
	m.Protected = manifestProtected
	return string(mustJSON(t, api.DeployRequest{App: "api", Version: apDigest, Manifest: *m, RequestID: "req-1", AllowRecreate: allowRecreate}))
}

func queryBody(t *testing.T, allowRecreate, manifestProtected bool) string {
	t.Helper()
	return string(mustJSON(t, api.AuthorizationQuery{Action: api.ActionDeploy, AllowRecreate: api.Flag(allowRecreate), ManifestProtected: api.Flag(manifestProtected)}))
}

// stateRows reads the environment's operation ids, approvals (id and status) and token_use rows straight from the fixture's
// database file, read-only. It fails the test when any read fails, so equal results mean equal state.
func stateRows(t *testing.T, f *approvalFixture) (operations []string, approvals []string, use map[string]int64) {
	t.Helper()
	path := filepath.ToSlash(filepath.Join(f.dir, "state.db"))
	if !strings.HasPrefix(path, "/") {
		path = "/" + path // a Windows drive letter is a path, not a URI authority: file:///C:/...
	}
	dsn := (&url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open state read-only: %v", err)
	}
	defer db.Close()
	column := func(query string) []string {
		t.Helper()
		rows, err := db.QueryContext(t.Context(), query, "lab")
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		defer rows.Close()
		out := []string{}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatalf("%s: %v", query, err)
			}
			out = append(out, s)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return out
	}
	operations = column(`SELECT id FROM operations WHERE environment=? ORDER BY id`)
	approvals = column(`SELECT id || ' ' || status FROM approvals WHERE environment=? ORDER BY id`)
	use = map[string]int64{}
	rows, err := db.QueryContext(t.Context(), `SELECT digest, last_used FROM token_use WHERE environment=?`, "lab")
	if err != nil {
		t.Fatalf("read token_use: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var digest string
		var at int64
		if err := rows.Scan(&digest, &at); err != nil {
			t.Fatalf("read token_use: %v", err)
		}
		use[digest] = at
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read token_use: %v", err)
	}
	return operations, approvals, use
}

func TestAuthorizationQueryAnswersEachCase(t *testing.T) {
	const plain = `{"action":"deploy"}`
	const recreate = `{"action":"deploy","allow_recreate":true}`
	type row struct {
		protected        []bool
		token, body      string
		decision, reason string
	}
	both, unprotected, protected := []bool{false, true}, []bool{false}, []bool{true}
	for _, tc := range []row{
		{both, apReadToken, plain, api.DecisionDenied, api.ReasonToken},
		{both, apAgentRead, plain, api.DecisionDenied, api.ReasonToken},
		{unprotected, apDeployToken, plain, api.DecisionAllowed, ""},
		{unprotected, apAgentDeploy, plain, api.DecisionAllowed, ""},
		{unprotected, apAgentDeploy, `{"action":"deploy","manifest_protected":true}`, api.DecisionRequiresApproval, api.ReasonProtected},
		{protected, apAgentDeploy, plain, api.DecisionRequiresApproval, api.ReasonProtected},
		{protected, apDeployToken, plain, api.DecisionAllowed, ""},
		{both, apDeployToken, recreate, api.DecisionDenied, api.ReasonAdminOption},
		{both, apAgentDeploy, recreate, api.DecisionDenied, api.ReasonAdminOption},
		{unprotected, apDeployToken, `{"action":"deploy","adopt":true}`, api.DecisionDenied, api.ReasonAdminOption},
		{unprotected, apDeployToken, `{"action":"deploy","replace_existing":true}`, api.DecisionDenied, api.ReasonAdminOption},
		{protected, apAdminToken, recreate, api.DecisionAllowed, ""},
		{protected, apAgentAdmin, recreate, api.DecisionRequiresApproval, api.ReasonProtected},
	} {
		for _, p := range tc.protected {
			caller := callerOfToken(t, tc.token)
			t.Run(fmt.Sprintf("protected=%t/%s/agent=%t/%s", p, caller.Scope, caller.Agent, tc.body), func(t *testing.T) {
				f := newApprovalFixture(t, p, nil)
				w := f.call(http.MethodPost, "/authorization", tc.token, tc.body)
				if want := answerBody(t, tc.decision, tc.reason, caller); w.Code != http.StatusOK || w.Body.String() != want {
					t.Errorf("answer = %d %q, want 200 %q", w.Code, w.Body.String(), want)
				}
			})
		}
	}
}

// admitted classifies the real answer to POST deploys, or fails the test. Exactly three answers are decisions.
func admitted(t *testing.T, w *httptest.ResponseRecorder) (decision, operationID string) {
	t.Helper()
	switch {
	case w.Code == http.StatusForbidden && w.Body.String() == `{"code":"forbidden","message":"forbidden"}`+"\n":
		return api.DecisionDenied, ""
	case w.Code == http.StatusAccepted && w.Header().Get("Kedgr-Approval") == "pending":
		var h held
		if json.Unmarshal(w.Body.Bytes(), &h) != nil || h.ID == "" {
			t.Fatalf("hold without an approval id: %s", w.Body.String())
		}
		return api.DecisionRequiresApproval, ""
	case w.Code == http.StatusAccepted && w.Header().Get("Kedgr-Approval") == "":
		var a api.OperationAccepted
		if json.Unmarshal(w.Body.Bytes(), &a) != nil || a.OperationID == "" || a.EventsURL == "" || w.Header().Get("Location") != a.EventsURL {
			t.Fatalf("admission without an operation: %v %s", w.Header(), w.Body.String())
		}
		return api.DecisionAllowed, a.OperationID
	}
	t.Fatalf("not a decision: %d %s", w.Code, w.Body.String())
	return "", ""
}

func TestAuthorizationQueryAgreesWithAdmission(t *testing.T) {
	for _, c := range callers {
		for _, allowRecreate := range []bool{false, true} {
			for _, protection := range []string{"none", "config", "manifest"} {
				t.Run(fmt.Sprintf("%s/recreate=%t/%s", c.name, allowRecreate, protection), func(t *testing.T) {
					f := newApprovalFixture(t, protection == "config", nil)
					engine1 := gateEngine{}
					f.ctrl.Engine = engine1
					f.ctrl.Hosts = hostOf(engine1)
					f.observeTerminal()
					t.Cleanup(func() { drainApprovalController(t, f.ctrl) })
					manifestProtected := protection == "manifest"
					q := f.call(http.MethodPost, "/authorization", c.token, queryBody(t, allowRecreate, manifestProtected))
					var answer api.AuthorizationAnswer
					if q.Code != http.StatusOK || json.Unmarshal(q.Body.Bytes(), &answer) != nil {
						t.Fatalf("query = %d %s", q.Code, q.Body.String())
					}
					decision, id := admitted(t, f.call(http.MethodPost, "/deploys", c.token, realDeployBody(t, allowRecreate, manifestProtected)))
					if id != "" {
						f.waitTerminal(id)
					}
					if answer.Decision != decision {
						t.Errorf("query decided %q, admission decided %q", answer.Decision, decision)
					}
				})
			}
		}
	}
}

func TestAuthorizationQueryChangesNothing(t *testing.T) {
	f := newApprovalFixture(t, true, nil)
	engine2 := untouchedEngine{}
	f.ctrl.Engine = engine2
	f.ctrl.Hosts = hostOf(engine2)
	beforeApprovals, beforeAudit, beforeFree := sideEffects(t, f)
	beforeOps, beforeRows, beforeUse := stateRows(t, f)
	for _, c := range callers {
		for _, body := range []string{`{"action":"deploy"}`, `{"action":"deploy","allow_recreate":true,"manifest_protected":true}`} {
			if w := f.call(http.MethodPost, "/authorization", c.token, body); w.Code != http.StatusOK {
				t.Errorf("%s %s = %d %s, want 200", c.name, body, w.Code, w.Body.String())
			}
		}
	}
	afterApprovals, afterAudit, afterFree := sideEffects(t, f)
	afterOps, afterRows, afterUse := stateRows(t, f)
	if !reflect.DeepEqual(afterApprovals, beforeApprovals) || !reflect.DeepEqual(afterRows, beforeRows) {
		t.Errorf("approvals changed: before %v, after %v", beforeRows, afterRows)
	}
	if !reflect.DeepEqual(afterAudit, beforeAudit) {
		t.Errorf("audit rows changed: before %#v, after %#v", beforeAudit, afterAudit)
	}
	if !reflect.DeepEqual(afterOps, beforeOps) {
		t.Errorf("operations changed: before %v, after %v", beforeOps, afterOps)
	}
	if !reflect.DeepEqual(afterUse, beforeUse) {
		t.Errorf("token use changed: before %v, after %v", beforeUse, afterUse)
	}
	if !beforeFree || !afterFree {
		t.Errorf("deploy lock free before = %t, after = %t, want both true", beforeFree, afterFree)
	}
	f.noOperation()
}

func TestAuthorizationQueryRefusesWhatItCannotAnswer(t *testing.T) {
	f := newApprovalFixture(t, true, nil)
	const invalid = `{"code":"bad_request","message":"invalid request"}` + "\n"
	const unsupported = `{"code":"bad_request","message":"unsupported action"}` + "\n"
	for _, tc := range []struct {
		method, token, body string
		status              int
		want                string
	}{
		{"POST", apAgentDeploy, `{"action":"deploy","volumes":true}`, 400, invalid},
		{"POST", apAgentDeploy, `{"action":"deploy","Adopt":true}`, 400, invalid},
		{"POST", apAgentDeploy, `{"action":"deploy","action":"deploy"}`, 400, invalid},
		{"POST", apAgentDeploy, `null`, 400, invalid},
		{"POST", apAgentDeploy, ``, 400, invalid},
		{"POST", apAgentDeploy, `{}`, 400, unsupported},
		{"POST", apAgentDeploy, `{"action":"rollback"}`, 400, unsupported},
		{"GET", apReadToken, ``, 405, `{"code":"method_not_allowed","message":"method not allowed"}` + "\n"},
		{"POST", "", `{"action":"deploy"}`, 401, `{"code":"unauthorized","message":"unauthorized"}` + "\n"},
	} {
		if w := f.call(tc.method, "/authorization", tc.token, tc.body); w.Code != tc.status || w.Body.String() != tc.want {
			t.Errorf("%s %q = %d %q, want %d %q", tc.method, tc.body, w.Code, w.Body.String(), tc.status, tc.want)
		}
	}
	if got, err := f.s.Approvals(t.Context(), "", f.now); err != nil || len(got) != 0 {
		t.Fatalf("approvals = %+v, %v; want none", got, err)
	}
}

// A boolean member of the query that is present must be a boolean: an explicit null is refused, not read as false, and
// leaves nothing behind. A member left out still means false.
func TestAuthorizationQueryRefusesANullBoolean(t *testing.T) {
	f := newApprovalFixture(t, false, nil)
	engine3 := untouchedEngine{}
	f.ctrl.Engine = engine3
	f.ctrl.Hosts = hostOf(engine3)
	beforeApprovals, beforeAudit, beforeFree := sideEffects(t, f)
	beforeOps, beforeRows, beforeUse := stateRows(t, f)
	const invalid = `{"code":"bad_request","message":"invalid request"}` + "\n"
	for _, member := range []string{"adopt", "replace_existing", "allow_recreate", "manifest_protected"} {
		for _, token := range []string{apDeployToken, apAgentDeploy} {
			body := `{"action":"deploy","` + member + `":null}`
			if w := f.call(http.MethodPost, "/authorization", token, body); w.Code != http.StatusBadRequest || w.Body.String() != invalid {
				t.Errorf("%s from %s = %d %q, want 400 %q", body, token[:16], w.Code, w.Body.String(), invalid)
			}
			body = `{"action":"deploy","` + member + `":false}`
			if w := f.call(http.MethodPost, "/authorization", token, body); w.Code != http.StatusOK {
				t.Errorf("%s from %s = %d %s, want 200", body, token[:16], w.Code, w.Body.String())
			}
		}
	}
	if w := f.call(http.MethodPost, "/authorization", apAgentDeploy, `{"action":"deploy"}`); w.Code != http.StatusOK || w.Body.String() != answerBody(t, api.DecisionAllowed, "", callerOfToken(t, apAgentDeploy)) {
		t.Errorf("a query without options = %d %s, want allowed", w.Code, w.Body.String())
	}
	afterApprovals, afterAudit, afterFree := sideEffects(t, f)
	afterOps, afterRows, afterUse := stateRows(t, f)
	if !reflect.DeepEqual(afterApprovals, beforeApprovals) || !reflect.DeepEqual(afterRows, beforeRows) {
		t.Errorf("approvals changed: before %v, after %v", beforeRows, afterRows)
	}
	if !reflect.DeepEqual(afterAudit, beforeAudit) {
		t.Errorf("audit rows changed: before %#v, after %#v", beforeAudit, afterAudit)
	}
	if !reflect.DeepEqual(afterOps, beforeOps) {
		t.Errorf("operations changed: before %v, after %v", beforeOps, afterOps)
	}
	if !reflect.DeepEqual(afterUse, beforeUse) {
		t.Errorf("token use changed: before %v, after %v", beforeUse, afterUse)
	}
	if !beforeFree || !afterFree {
		t.Errorf("deploy lock free before = %t, after = %t, want both true", beforeFree, afterFree)
	}
	f.noOperation()
}

func TestAuthorizationQueryRecordsNoTokenUse(t *testing.T) {
	f := newApprovalFixture(t, false, nil)
	use := func() map[string]time.Time {
		t.Helper()
		got, err := f.s.TokenUse(t.Context())
		if err != nil {
			t.Fatalf("read token use: %v", err)
		}
		return got
	}
	before := use()
	for _, token := range []string{apReadToken, apDeployToken, apAgentDeploy} {
		if _, ok := before[Digest(token)]; ok {
			t.Fatalf("token %s used before the test", token[:16])
		}
	}
	for _, token := range []string{apReadToken, apDeployToken, apAgentDeploy} {
		for _, body := range []string{`{"action":"deploy"}`, `{"action":"deploy","allow_recreate":true}`} {
			if w := f.call(http.MethodPost, "/authorization", token, body); w.Code != http.StatusOK {
				t.Fatalf("query %s = %d %s", body, w.Code, w.Body.String())
			}
		}
	}
	if after := use(); !reflect.DeepEqual(after, before) {
		t.Errorf("a query recorded token use: before %v, after %v", before, after)
	}

	h := failedEnvironmentHandler(f.cfg, f.s, "test reason")
	failed := func(method, path, token string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/v1/projects/demo/environments/lab"+path, strings.NewReader(`{"action":"deploy"}`))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"code":"environment_failed"`) {
			t.Fatalf("failed environment %s %s = %d %s", method, path, w.Code, w.Body.String())
		}
		return w
	}
	failed(http.MethodPost, "/authorization", apDeployToken)
	if after := use(); !reflect.DeepEqual(after, before) {
		t.Errorf("a query on a failed environment recorded token use: before %v, after %v", before, after)
	}

	// Every other request still records its token's use.
	failed(http.MethodGet, "/audit", apDeployToken)
	if at, ok := use()[Digest(apDeployToken)]; !ok || !at.Equal(f.now) {
		t.Errorf("audit on a failed environment recorded use at %v (%t), want %v", at, ok, f.now)
	}
	if w := f.call(http.MethodGet, "/audit", apReadToken, ""); w.Code != http.StatusOK {
		t.Fatalf("audit = %d %s", w.Code, w.Body.String())
	}
	if at, ok := use()[Digest(apReadToken)]; !ok || !at.Equal(f.now) {
		t.Errorf("audit recorded use at %v (%t), want %v", at, ok, f.now)
	}
}

func TestAuthorizationQueryFailsWhenAdmissionCannotReadProtection(t *testing.T) {
	const unavailable = `{"code":"state_unavailable","message":"state unavailable"}` + "\n"
	const forbidden = `{"code":"forbidden","message":"forbidden"}` + "\n"
	for _, tc := range []struct {
		name             string
		protected        bool
		token            string
		allowRecreate    bool
		queryStatus      int
		queryBody        string // empty: the answer for decision and reason below
		decision, reason string
		realStatus       int
		realBody         string
	}{
		{"agent with an option", false, apAgentDeploy, true, 503, unavailable, "", "", 503, unavailable},
		{"agent", false, apAgentDeploy, false, 503, unavailable, "", "", 503, unavailable},
		{"person with an option", false, apDeployToken, true, 200, "", api.DecisionDenied, api.ReasonAdminOption, 403, forbidden},
		{"agent with an option, configured protection", true, apAgentDeploy, true, 200, "", api.DecisionDenied, api.ReasonAdminOption, 403, forbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newApprovalFixture(t, tc.protected, nil)
			if err := f.s.Close(); err != nil {
				t.Fatal(err)
			}
			want := tc.queryBody
			if want == "" {
				want = answerBody(t, tc.decision, tc.reason, callerOfToken(t, tc.token))
			}
			if w := f.call(http.MethodPost, "/authorization", tc.token, queryBody(t, tc.allowRecreate, false)); w.Code != tc.queryStatus || w.Body.String() != want {
				t.Errorf("query = %d %q, want %d %q", w.Code, w.Body.String(), tc.queryStatus, want)
			}
			if w := f.call(http.MethodPost, "/deploys", tc.token, realDeployBody(t, tc.allowRecreate, false)); w.Code != tc.realStatus || w.Body.String() != tc.realBody {
				t.Errorf("POST deploys = %d %q, want %d %q", w.Code, w.Body.String(), tc.realStatus, tc.realBody)
			}
		})
	}
}
