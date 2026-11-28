package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"berthy/internal/api"
	"berthy/internal/deploy"
	"berthy/internal/engine"
	"berthy/internal/scope"
	"berthy/internal/state"
)

func TestLogicalInventoryPreservesForeignAndGroupsBindings(t *testing.T) {
	apps := []api.App{{Ref: api.AppRef{Kind: "swarm", Name: "legacy-web"}, Roles: []api.Role{{Name: "legacy-web", Running: 2}}}, {Ref: api.AppRef{Kind: "swarm", Name: "worker-svc"}, Roles: []api.Role{{Name: "worker-svc", Running: 1}}}, {Ref: api.AppRef{Kind: "swarm", Name: "foreign"}, Roles: []api.Role{{Name: "foreign"}}}, {Ref: api.AppRef{Kind: "compose", Name: "other"}}}
	bindings := []state.Binding{{App: "api", Role: "web", Name: "legacy-web", ServiceID: "a"}, {App: "api", Role: "worker", Name: "worker-svc", ServiceID: "b"}}
	out := logicalInventory(apps, bindings, map[string]string{"legacy-web": "a", "worker-svc": "b"})
	if len(out) != 3 {
		t.Fatalf("apps %v", out)
	}
	var image api.App
	foreign := false
	for _, a := range out {
		if a.Ref.Kind == "image" && a.Ref.Name == "api" {
			image = a
		}
		if a.Ref.Name == "foreign" {
			foreign = true
		}
	}
	if !foreign || len(image.Roles) != 2 || image.Roles[0].Name != "web" || image.Roles[0].Running != 2 || image.Roles[1].Name != "worker" {
		t.Fatalf("image %v foreign %v", image, foreign)
	}
}
func TestLogicalInventoryNeverBindsMismatchedServiceID(t *testing.T) {
	apps := []api.App{{Ref: api.AppRef{Kind: "swarm", Name: "svc"}, Roles: []api.Role{{Name: "svc"}}}}
	bindings := []state.Binding{{App: "app", Role: "web", Name: "svc", ServiceID: "expected"}}
	out := logicalInventory(apps, bindings, map[string]string{"svc": "foreign"})
	for _, a := range out {
		if a.Ref.Kind == "image" && len(a.Roles) > 0 && len(a.Roles[0].Replicas) > 0 {
			t.Fatal("bound foreign service")
		}
	}
	if len(out) != 2 {
		t.Fatalf("foreign inventory lost: %v", out)
	}
}

func TestInventoryLeavesOutWhatOtherEnvironmentsHold(t *testing.T) {
	e := inventoryDocker(t)
	d := &deploy.Controller{Foreign: func(context.Context) (deploy.Foreign, error) {
		return deploy.Foreign{Claims: map[state.Claim]bool{{Kind: state.ClaimService, Name: "foreign"}: true, {Kind: state.ClaimComposeProject, Name: "foreign-compose"}: true}}, nil
	}}
	apps, err := appInventory(context.Background(), e, d)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range apps {
		if a.Ref.Name == "foreign" || a.Ref.Name == "foreign-compose" {
			t.Fatalf("foreign app visible: %+v", apps)
		}
	}
	if len(apps) != 2 {
		t.Fatalf("unclaimed apps lost: %+v", apps)
	}
}

func TestInventoryFailsWhenTheOtherClaimsCannotBeRead(t *testing.T) {
	d := &deploy.Controller{Foreign: func(context.Context) (deploy.Foreign, error) { return deploy.Foreign{}, errors.New("unavailable") }}
	if apps, err := appInventory(context.Background(), inventoryDocker(t), d); err == nil {
		t.Fatalf("partial inventory: %+v", apps)
	}
}

func TestAmbiguousAppHintUsesSafeName(t *testing.T) {
	const malformed = "web private-marker"
	e := inventoryEngine(t, func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/v1.44") {
		case "/containers/json":
			fmt.Fprintf(w, `[{"Id":"valid","Labels":{"com.docker.compose.project":"web","com.docker.compose.service":"db"}},{"Id":"malformed","Labels":{"com.docker.compose.project":%q,"com.docker.compose.service":"db"}}]`, malformed)
		case "/services":
			fmt.Fprintf(w, `[{"ID":"valid","Spec":{"Name":"web"}},{"ID":"malformed","Spec":{"Name":%q}}]`, malformed)
		case "/tasks":
			fmt.Fprint(w, `[]`)
		case "/containers/valid/json", "/containers/malformed/json":
			fmt.Fprint(w, `{}`)
		default:
			t.Errorf("unexpected Docker request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	h := Handler(Config{Project: "demo", Environment: "lab", Tokens: []Token{{Digest: Digest(apReadToken), Scope: "read"}}}, e)
	for _, tc := range []struct{ name, selector, message string }{
		{"valid", "web", "ambiguous app; use image:web, swarm:web or compose:web"},
		{"malformed", malformed, "ambiguous app; use image:, swarm: or compose:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := serve(h, http.MethodGet, "/v1/projects/demo/environments/lab/apps/"+url.PathEscape(tc.selector), apReadToken, "")
			assertErrorResponse(t, w, http.StatusConflict, "conflict", tc.message)
		})
	}
}

func TestPSAndAppMonitorShowOnlyOwnedAppsWithUnreadableSibling(t *testing.T) {
	id := scope.ID{Project: "one", Environment: "dev"}
	peer := scope.ID{Project: "two", Environment: "dev"}
	sh, f := hostedFile(t, id, peer)
	sh.Engine = inventoryEngine(t, func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/v1.44") {
		case "/containers/json":
			fmt.Fprint(w, `[]`)
		case "/services":
			fmt.Fprint(w, `[{"ID":"ours","Spec":{"Name":"web-svc","Mode":{"Replicated":{"Replicas":1}}}},{"ID":"replacement","Spec":{"Name":"old-svc"}},{"ID":"listed","Spec":{"Name":"flipped-svc"}},{"ID":"b","Spec":{"Name":"foreign"}},{"ID":"c","Spec":{"Name":"unattributed"}},{"ID":"d","Spec":{"Name":"legacy"}}]`)
		case "/services/web-svc":
			fmt.Fprint(w, `{"ID":"ours"}`)
		case "/services/old-svc":
			fmt.Fprint(w, `{"ID":"replacement"}`)
		case "/services/flipped-svc":
			fmt.Fprint(w, `{"ID":"bound"}`)
		case "/tasks":
			fmt.Fprint(w, `[{"ID":"local-task","ServiceID":"ours","DesiredState":"running","Status":{"State":"running"}},{"ID":"foreign-task","ServiceID":"replacement","DesiredState":"running","Status":{"State":"running"}},{"ID":"listed-task","ServiceID":"listed","DesiredState":"running","Status":{"State":"running"}}]`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	h, err := Open(sh, f)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	r := h.runtimes[id]
	recordBoundRelease(t, r.deployment.Store, "seed", `{"project":"one","network":"overlay","apps":{"web":{"kind":"image","image":"example/web","roles":{"web":{},"old":{},"flipped":{}}}}}`,
		[]state.Binding{{App: "web", Role: "web", Name: "web-svc", ServiceID: "ours"}, {App: "web", Role: "old", Name: "old-svc", ServiceID: "stale"}, {App: "web", Role: "flipped", Name: "flipped-svc", ServiceID: "bound"}})
	ctx := context.Background()
	if err = r.deployment.Store.AddClaims(ctx, []state.Claim{{Kind: state.ClaimService, Name: "legacy"}, {Kind: state.ClaimService, Name: "old-svc"}}); err != nil {
		t.Fatal(err)
	}
	h.runtimes[peer].deployment.Store.Close()

	w := serve(h, "GET", id.APIPath()+"apps", adminOf(f, 0), "")
	var apps []api.App
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &apps) != nil {
		t.Errorf("scoped apps: %d %s", w.Code, w.Body.String())
	} else if len(apps) != 2 || apps[0].Ref != (api.AppRef{Kind: "image", Name: "web"}) ||
		apps[1].Ref != (api.AppRef{Kind: "swarm", Name: "legacy"}) || len(apps[0].Roles) != 3 {
		t.Errorf("owned apps: %+v", apps)
	} else {
		flipped, old, live := apps[0].Roles[0], apps[0].Roles[1], apps[0].Roles[2]
		if flipped.Name != "flipped" || flipped.Running != 0 || len(flipped.Replicas) != 0 {
			t.Errorf("listed service was attributed to a different inspected ID: %+v", flipped)
		}
		if old.Name != "old" || old.Running != 0 || len(old.Replicas) != 0 ||
			live.Name != "web" || live.Running != 1 || len(live.Replicas) != 1 || live.Replicas[0].TaskID != "local-task" {
			t.Errorf("owned roles: %+v", apps[0].Roles)
		}
	}
	var names []string
	for _, check := range r.monitoring.appChecks(ctx, nil) {
		names = append(names, check.Name())
	}
	slices.Sort(names)
	if want := []string{"down:web/flipped", "down:web/old", "down:web/web", "restarts:web/flipped", "restarts:web/old", "restarts:web/web"}; !slices.Equal(names, want) {
		t.Errorf("app checks: got %v, want %v", names, want)
	}
}

func inventoryDocker(t *testing.T) *engine.Engine {
	t.Helper()
	return inventoryEngine(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/images/json"):
			fmt.Fprint(w, `[]`)
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			fmt.Fprint(w, `[{"Id":"a","Labels":{"com.docker.compose.project":"foreign-compose","com.docker.compose.service":"db"}},{"Id":"b","Labels":{"com.docker.compose.project":"unclaimed-compose","com.docker.compose.service":"db"}}]`)
		case strings.HasSuffix(r.URL.Path, "/services"):
			fmt.Fprint(w, `[{"ID":"a","Spec":{"Name":"foreign"}},{"ID":"b","Spec":{"Name":"unclaimed"}}]`)
		case strings.HasSuffix(r.URL.Path, "/tasks"):
			fmt.Fprint(w, `[]`)
		default:
			w.WriteHeader(404)
		}
	})
}

func inventoryEngine(t *testing.T, handler http.HandlerFunc) *engine.Engine {
	t.Helper()
	dir, err := os.MkdirTemp("", "bty-inventory-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("unix socket: %v", err)
	}
	srv := &http.Server{Handler: handler}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	return engine.New(sock)
}
