package agent

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"kedgr/internal/engine"
	"kedgr/internal/logs"
	"kedgr/internal/nodeproto"
)

// A log read of two replicas on one registered server looks that server up once: one hello serves the replica selection
// and both opens, and the read has both sources. Apps, which reads the inventory first, asks for one hello of its own.
func TestLogsLookUpARemoteServerOnce(t *testing.T) {
	var hellos atomic.Int32
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch path := r.URL.Path; {
		case path == nodeproto.HelloPath:
			hellos.Add(1)
			fmt.Fprintf(w, `{"protocol":%d,"node_id":"n2"}`, nodeproto.Protocol)
		case path == "/v1.44/containers/json":
			io.WriteString(w, `[{"Id":"c1","Labels":{"com.docker.swarm.task.id":"T1"}},{"Id":"c2","Labels":{"com.docker.swarm.task.id":"T2"}}]`) //nolint:errcheck // The agent's decode determines the result.
		case path == "/v1.44/containers/c1/json" || path == "/v1.44/containers/c2/json":
			io.WriteString(w, `{"RestartCount":0,"State":{"Running":true},"Config":{"Tty":false}}`) //nolint:errcheck // The agent's decode determines the result.
		case path == "/v1.44/containers/c1/logs" || path == "/v1.44/containers/c2/logs":
			id := strings.Split(path, "/")[3]
			w.Write(dockerFrame(1, []byte("2026-01-01T00:00:0"+id[1:]+"Z line from "+id+"\n"))) //nolint:errcheck // The agent's read determines the result.
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(node.Close)
	dir, err := os.MkdirTemp("", "kedgr-logs-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("unix socket: %v", err)
	}
	agentDocker := map[string]string{
		"/v1.44/info":            `{"Swarm":{"NodeID":"n1"}}`,
		"/v1.44/nodes":           `[{"ID":"n1","Description":{"Hostname":"box"}},{"ID":"n2","Spec":{"Labels":{"kedgr.server":"api2"}}}]`,
		"/v1.44/containers/json": `[]`,
		"/v1.44/services":        `[{"ID":"web-id","Spec":{"Name":"web","Mode":{"Replicated":{"Replicas":2}}}}]`,
		"/v1.44/tasks": `[{"ID":"T1","ServiceID":"web-id","NodeID":"n2","DesiredState":"running","Status":{"State":"running","ContainerStatus":{"ContainerID":"c1"}}},` +
			`{"ID":"T2","ServiceID":"web-id","NodeID":"n2","DesiredState":"running","Status":{"State":"running","ContainerStatus":{"ContainerID":"c2"}}}]`,
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := agentDocker[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, body) //nolint:errcheck // The agent's decode determines the result.
	})}
	served := make(chan struct{})
	go func() {
		defer close(served)
		srv.Serve(l) //nolint:errcheck // Close ends Serve; the test reads the handler's answers.
	}()
	t.Cleanup(func() {
		srv.Close() //nolint:errcheck // Closing the listener and its connections is all the test needs.
		<-served
	})
	e := engine.New(sock, "box", []engine.Remote{{NodeID: "n2", Address: netip.MustParseAddrPort(node.Listener.Addr().String()), Token: []byte("node token")}})
	w := httptest.NewRecorder()
	serveLogs(w, httptest.NewRequest("GET", "/logs", nil), e, "web", nil, newLimits())
	if w.Code != 200 {
		t.Fatalf("logs: %d %s", w.Code, w.Body.String())
	}
	var rows []logs.Record
	if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
		t.Fatalf("logs %s: %v", w.Body.String(), err)
	}
	var messages []string
	for _, r := range rows {
		messages = append(messages, r.Message)
	}
	if !slices.Equal(messages, []string{"line from c1", "line from c2"}) {
		t.Errorf("messages %q, want one line from each replica", messages)
	}
	if n := hellos.Load(); n != 2 {
		t.Errorf("%d hellos, want 2: one for Apps and one for the log read", n)
	}
}
