package engine

import (
	"context"
	"net/http"
	"reflect"
	"testing"
)

func TestNodesDecodeTheManagersList(t *testing.T) {
	e := fakeEngine(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/v1.44/nodes" {
			t.Errorf("unexpected Docker request %s", r.URL.Path)
			return response(404, `{}`), nil
		}
		// n3 is being demoted: its spec says worker while Docker still reports its manager status.
		return response(200, `[
{"ID":"n1","Description":{"Hostname":"box"},"Spec":{"Role":"manager","Availability":"active","Labels":{"kedgr.server":"api1"}},"Status":{"State":"ready","Addr":"10.0.0.1"},"ManagerStatus":{"Leader":true,"Reachability":"reachable","Addr":"10.0.0.1:2377"}},
{"ID":"n2","Description":{"Hostname":"w2"},"Spec":{"Role":"worker","Availability":"drain"},"Status":{"State":"down","Addr":"10.0.0.2"}},
{"ID":"n3","Description":{"Hostname":"w3"},"Spec":{"Role":"worker","Availability":"pause","Labels":{}},"Status":{"State":"ready","Addr":"10.0.0.3"},"ManagerStatus":{"Reachability":"unreachable","Addr":"10.0.0.3:2377"}}]`), nil
	})
	got, err := e.Nodes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []Node{
		{ID: "n1", Hostname: "box", Role: "manager", Availability: "active", State: "ready", Addr: "10.0.0.1", Labels: map[string]string{"kedgr.server": "api1"}},
		{ID: "n2", Hostname: "w2", Role: "worker", Availability: "drain", State: "down", Addr: "10.0.0.2"},
		{ID: "n3", Hostname: "w3", Role: "worker", Availability: "pause", State: "ready", Addr: "10.0.0.3", Labels: map[string]string{}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("nodes %+v\nwant %+v", got, want)
	}
}

func TestServerNamesAreUnique(t *testing.T) {
	label := func(name string) map[string]string { return map[string]string{"kedgr.server": name} }
	nodes := []Node{
		{ID: "agent00000000000000000001", Hostname: "box"},
		// A worker labelled with the agent's name, and two workers with the same hostname.
		{ID: "likeagent0000000000000002", Hostname: "w2", Labels: label("box")},
		{ID: "webone0000000000000000003", Hostname: "web"},
		{ID: "webtwo0000000000000000004", Hostname: "web"},
		// A label that is no identifier falls back to the hostname; a hostname that is no DNS name, to the ID.
		{ID: "badlabel00000000000000005", Hostname: "db-1", Labels: label("Not An Identifier")},
		{ID: "badhost000000000000000006", Hostname: "-bad-"},
		{ID: "labelled00000000000000007", Hostname: "w7", Labels: label("api2")},
		// Two unnamed nodes whose 12-character prefixes are equal get their full IDs.
		{ID: "sameprefix00aaaaaaaaaaaa8", Hostname: "dup"},
		{ID: "sameprefix00bbbbbbbbbbbb9", Hostname: "dup"},
	}
	got := ServerNames("agent00000000000000000001", "box", nodes)
	want := map[string]string{
		"agent00000000000000000001": "box",
		"likeagent0000000000000002": "likeagent000",
		"webone0000000000000000003": "webone000000",
		"webtwo0000000000000000004": "webtwo000000",
		"badlabel00000000000000005": "db-1",
		"badhost000000000000000006": "badhost00000",
		"labelled00000000000000007": "api2",
		"sameprefix00aaaaaaaaaaaa8": "sameprefix00aaaaaaaaaaaa8",
		"sameprefix00bbbbbbbbbbbb9": "sameprefix00bbbbbbbbbbbb9",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("server names %v\nwant %v", got, want)
	}
	seen := map[string]string{}
	for id, name := range got {
		if other, ok := seen[name]; ok {
			t.Errorf("nodes %s and %s are both named %s", id, other, name)
		}
		seen[name] = id
	}
}
