package engine

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"testing"
)

func TestDaemonReadsAreTyped(t *testing.T) {
	var paths []string
	e := fakeEngine(func(r *http.Request) (*http.Response, error) {
		paths = append(paths, r.URL.Path)
		switch r.URL.Path {
		case "/v1.44/info":
			return response(200, `{"Name":"box","DockerRootDir":"/srv/docker","LoggingDriver":"local","MemoryLimit":true,"Swarm":{"NodeID":"n1","LocalNodeState":"active","ControlAvailable":true}}`), nil
		case "/version":
			return response(200, `{"ApiVersion":"1.47","MinAPIVersion":"1.24","Arch":"arm64"}`), nil
		case "/v1.44/system/df":
			return response(200, `{"LayersSize":42,"Images":[{"Size":7}]}`), nil
		case "/v1.44/networks":
			var filters map[string][]string
			if err := json.Unmarshal([]byte(r.URL.Query().Get("filters")), &filters); err != nil {
				t.Errorf("network filters %q: %v", r.URL.Query().Get("filters"), err)
			}
			if want := map[string][]string{"label": {"com.docker.compose.project=p"}}; !reflect.DeepEqual(filters, want) {
				t.Errorf("network filters %v, want %v", filters, want)
			}
			return response(200, `[{"Name":"p_default"},{"Name":"p_back"}]`), nil
		}
		t.Errorf("unexpected Docker request %s", r.URL.Path)
		return response(404, `{}`), nil
	})
	ctx := context.Background()
	info, err := e.Info(ctx)
	limit := true
	if want := (DaemonInfo{Name: "box", DockerRootDir: "/srv/docker", LoggingDriver: "local", MemoryLimit: &limit, Swarm: SwarmInfo{NodeID: "n1", LocalNodeState: "active", ControlAvailable: true}}); err != nil || !reflect.DeepEqual(info, want) {
		t.Fatalf("info %+v, %v; want %+v", info, err, want)
	}
	if v, err := e.Version(ctx); err != nil || v != (DaemonVersion{APIVersion: "1.47", MinAPIVersion: "1.24", Arch: "arm64"}) {
		t.Fatalf("version %+v, %v", v, err)
	}
	if d, err := e.DiskUsage(ctx); err != nil || d.LayersSize != 42 || len(d.Images) != 1 || d.Images[0].Size != 7 {
		t.Fatalf("disk usage %+v, %v", d, err)
	}
	if names, err := e.ProjectNetworks(ctx, "p"); err != nil || !slices.Equal(names, []string{"p_default", "p_back"}) {
		t.Fatalf("project networks %v, %v", names, err)
	}
	if want := []string{"/v1.44/info", "/version", "/v1.44/system/df", "/v1.44/networks"}; !slices.Equal(paths, want) {
		t.Fatalf("requests %v, want %v", paths, want)
	}

	down := fakeEngine(func(*http.Request) (*http.Response, error) { return response(500, `{}`), nil })
	var status *StatusError
	if _, err := down.Info(ctx); !errors.As(err, &status) || status.Code != 500 {
		t.Fatalf("info on a failing daemon: %v", err)
	}
}
