package api_test

import (
	"net/http"
	"testing"

	"kedgr/internal/api"
	"kedgr/internal/engine"
)

func TestSelect(t *testing.T) {
	composeDB := api.AppRef{Kind: "compose", Name: "custom-db"}
	swarmDB := api.AppRef{Kind: "swarm", Name: "db"}
	imageAPI := api.AppRef{Kind: "image", Name: "api"}
	apps := []api.App{
		{Ref: composeDB, AppKey: "db"},
		{Ref: swarmDB},
		{Ref: api.AppRef{Kind: "swarm", Name: "web"}},
		{Ref: api.AppRef{Kind: "compose", Name: "web"}},
		{Ref: imageAPI, AppKey: "api"},
		{Ref: api.AppRef{Kind: "swarm", Name: "api"}},
	}
	duplicates := []api.App{
		{Ref: api.AppRef{Kind: "image", Name: "dup"}, AppKey: "dup"},
		{Ref: api.AppRef{Kind: "compose", Name: "custom-dup"}, AppKey: "dup"},
	}
	for _, tc := range []struct {
		name string
		apps []api.App
		code int
		ref  api.AppRef
	}{
		{"db", apps, http.StatusOK, composeDB},
		{"custom-db", apps, http.StatusOK, composeDB},
		{"compose:custom-db", apps, http.StatusOK, composeDB},
		{"swarm:db", apps, http.StatusOK, swarmDB},
		{"compose:db", apps, http.StatusNotFound, api.AppRef{}},
		{"api", apps, http.StatusOK, imageAPI},
		{"web", apps, http.StatusConflict, api.AppRef{}},
		{"missing", apps, http.StatusNotFound, api.AppRef{}},
		{"dup", duplicates, http.StatusConflict, api.AppRef{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, code := engine.Select(tc.apps, tc.name)
			if code != tc.code || app.Ref != tc.ref {
				t.Errorf("got %d %+v, want %d %+v", code, app.Ref, tc.code, tc.ref)
			}
		})
	}
}
