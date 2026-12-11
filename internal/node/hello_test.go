package node

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync"
	"testing"

	"kedgr/internal/metrics"
	"kedgr/internal/nodeproto"
	"kedgr/internal/strictjson"
)

func TestNodeHelloNamesItsNode(t *testing.T) {
	docker := newFakeDocker(t)
	h := newTestHandler(t, docker.dial, fakeHost{})
	w := serve(h, "GET", nodeproto.HelloPath, authorized())
	var hello nodeproto.Hello
	if err := strictjson.Unmarshal(w.Body.Bytes(), &hello); err != nil || w.Code != http.StatusOK {
		t.Fatalf("hello: %d %s %v", w.Code, w.Body, err)
	}
	if hello != (nodeproto.Hello{Protocol: 2, NodeID: "abcdefghijklmnopqrstuvwxy"}) {
		t.Fatalf("hello %+v", hello)
	}
	if got := docker.requests(); len(got) != 1 || got[0].URI != "/v1.44/info" {
		t.Fatalf("Docker received %+v", got)
	}

	for name, c := range map[string]struct {
		status         int
		info, location string
	}{
		"Docker failing":     {http.StatusInternalServerError, `{"message":"boom"}`, ""},
		"an unreadable info": {http.StatusOK, `{"Swarm":`, ""},
		"a redirect":         {http.StatusTemporaryRedirect, "", "/v1.44/containers/json"},
		"trailing junk":      {http.StatusOK, `{"Swarm":{"NodeID":"abcdefghijklmnopqrstuvwxy"}} x`, ""},
		"a second value":     {http.StatusOK, `{"Swarm":{"NodeID":"abcdefghijklmnopqrstuvwxy"}} {}`, ""},
		"no Swarm node ID":   {http.StatusOK, `{"Name":"host-1","Swarm":{"NodeID":""}}`, ""},
		"no Swarm":           {http.StatusOK, `{"Name":"host-1"}`, ""},
	} {
		docker.mu.Lock()
		docker.infoStatus, docker.info, docker.infoLocation = c.status, c.info, c.location
		docker.mu.Unlock()
		docker.reset()
		if w := serve(h, "GET", nodeproto.HelloPath, authorized()); w.Code != http.StatusBadGateway || w.Body.Len() != 0 {
			t.Errorf("%s: %d %q", name, w.Code, w.Body)
		}
		// The node reads /info once and never follows the answer anywhere else.
		if got := docker.requests(); len(got) != 1 || got[0].URI != "/v1.44/info" {
			t.Errorf("%s: Docker received %+v", name, got)
		}
	}

	unreachable := newTestHandler(t, func(context.Context) (net.Conn, error) { return nil, errors.New("no socket") }, fakeHost{})
	if w := serve(unreachable, "GET", nodeproto.HelloPath, authorized()); w.Code != http.StatusBadGateway || w.Body.Len() != 0 {
		t.Errorf("Docker unreachable: %d %q", w.Code, w.Body)
	}
}

func TestNodeHostAnswersItsSample(t *testing.T) {
	docker := newFakeDocker(t)
	total := uint64(4096)
	h := newTestHandler(t, docker.dial, fakeHost{metrics.Host{MemoryTotal: &total, Load: []float64{0.5}}})
	w := serve(h, "GET", nodeproto.HostPath, authorized())
	var host metrics.Host
	if err := strictjson.Unmarshal(w.Body.Bytes(), &host); err != nil || w.Code != http.StatusOK {
		t.Fatalf("host: %d %s %v", w.Code, w.Body, err)
	}
	if host.MemoryTotal == nil || *host.MemoryTotal != total || len(host.Load) != 1 || host.Load[0] != 0.5 {
		t.Fatalf("host %+v", host)
	}
	if got := docker.requests(); len(got) != 0 {
		t.Fatalf("Docker received %+v", got)
	}
}

// unsyncHost changes its state on every Read without a lock, as metrics' LinuxHost keeps CPU counters between samples.
type unsyncHost struct{ reads int }

func (h *unsyncHost) Read(context.Context) metrics.Host {
	h.reads++
	return metrics.Host{}
}

// TestNodeHostReadsOneSampleAtATime serves concurrent HostPath requests. The race detector (go test -race) fails it when
// the node lets two reads of the same HostReader overlap.
func TestNodeHostReadsOneSampleAtATime(t *testing.T) {
	docker := newFakeDocker(t)
	host := &unsyncHost{}
	h := newTestHandler(t, docker.dial, host)
	const requests = 8
	codes := make(chan int, requests)
	var wg sync.WaitGroup
	for range requests {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes <- serve(h, "GET", nodeproto.HostPath, authorized()).Code
		}()
	}
	wg.Wait()
	close(codes)
	for code := range codes {
		if code != http.StatusOK {
			t.Errorf("host: %d", code)
		}
	}
	if host.reads != requests {
		t.Fatalf("%d reads, want %d", host.reads, requests)
	}
}
