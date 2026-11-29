package api

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestInventoryContract(t *testing.T) {
	yes, no := true, false
	apps := []App{
		{Ref: AppRef{Kind: "image", Name: "api"}, Managed: &yes, AppKey: "api", Roles: []Role{{Name: "web", DockerName: "actual-web"}, {Name: "worker", DockerName: "actual-worker"}}},
		{Ref: AppRef{Kind: "compose", Name: "custom-project"}, Managed: &yes, AppKey: "db", DockerName: "custom-project"},
		{Ref: AppRef{Kind: "swarm", Name: "foreign"}, Managed: &no, DockerName: "foreign"},
	}
	for i, want := range []struct{ name, docker string }{{"api", "2 services"}, {"db", "custom-project"}, {"foreign", "foreign"}} {
		if got := apps[i].DisplayName(); got != want.name {
			t.Errorf("DisplayName = %q, want %q", got, want.name)
		}
		if got := apps[i].DisplayDockerName(); got != want.docker {
			t.Errorf("DisplayDockerName = %q, want %q", got, want.docker)
		}
	}
	for _, tc := range []struct {
		apps    []App
		all     bool
		indices []int
		showing bool
	}{
		{apps, false, []int{0, 1}, false}, {apps, true, []int{0, 1, 2}, true},
		{apps[2:], false, []int{}, false}, {nil, false, []int{}, false}, {nil, true, []int{}, true},
		{[]App{{Ref: AppRef{Kind: "image", Name: "old"}}, apps[2]}, false, []int{0, 1}, true},
	} {
		got, showing := InventoryRows(tc.apps, tc.all)
		if !reflect.DeepEqual(got, tc.indices) || showing != tc.showing {
			t.Errorf("InventoryRows = %v, %v; want %v, %v", got, showing, tc.indices, tc.showing)
		}
	}
	for _, tc := range []struct {
		app  App
		want string
	}{
		{App{Ref: AppRef{Kind: "image", Name: "old"}}, "-"},
		{App{Ref: AppRef{Kind: "swarm", Name: "old-service"}}, "old-service"},
		{App{Ref: AppRef{Kind: "compose", Name: "old-project"}}, "old-project"},
		{App{Ref: AppRef{Kind: "image", Name: "api"}, DockerName: "adopted"}, "adopted"},
	} {
		if got := tc.app.DisplayDockerName(); got != tc.want {
			t.Errorf("DisplayDockerName = %q, want %q", got, tc.want)
		}
	}
	data, err := json.Marshal(apps[2])
	if err != nil {
		t.Fatal(err)
	}
	var round App
	if err := json.Unmarshal(data, &round); err != nil {
		t.Fatal(err)
	}
	if round.Managed == nil || *round.Managed {
		t.Errorf("explicit false lost in %s", data)
	}
}
