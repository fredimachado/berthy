package engine

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"
)

func TestAppsReadsHostsBeforeTheCluster(t *testing.T) {
	var (
		mu    sync.Mutex
		paths []string
	)
	listing := 200
	e := fakeEngine(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/v1.44/containers/json":
			if r.URL.Query().Get("all") != "1" {
				t.Errorf("container list %s, want all containers, stopped ones too", r.URL.String())
			}
			return response(listing, `[]`), nil
		case "/v1.44/services":
			return response(200, `[]`), nil
		}
		t.Errorf("unexpected Docker request %s", r.URL.Path)
		return response(404, `{}`), nil
	})
	if _, err := e.Apps(context.Background()); err != nil {
		t.Fatal(err)
	}
	if want := []string{"/v1.44/containers/json", "/v1.44/services"}; !slices.Equal(paths, want) {
		t.Fatalf("requests %v, want %v", paths, want)
	}

	paths, listing = nil, 500
	apps, err := e.Apps(context.Background())
	var status *StatusError
	if apps != nil || !errors.As(err, &status) || status.Code != 500 {
		t.Fatalf("apps %v, %v; want the container listing's status 500", apps, err)
	}
	if want := []string{"/v1.44/containers/json"}; !slices.Equal(paths, want) {
		t.Fatalf("requests after a failed container listing %v, want %v", paths, want)
	}
}
