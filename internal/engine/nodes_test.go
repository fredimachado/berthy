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
