package agentclient

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"kedgr/internal/session"
)

// An import's connection belongs to its context: ending the context after the upgrade closes it, so a caller that gives up
// never leaves the agent waiting on a stream that no one feeds.
func TestOpenHandoffImportClosesOnCancel(t *testing.T) {
	bodies := make(chan string, 1)
	peerClosed := make(chan error, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil || r.URL.Path != "/v1/projects/demo/environments/lab/handoff/volumes/demo-lab_data/import" {
			http.Error(w, "bad request", 400)
			return
		}
		bodies <- string(b)
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		if _, err = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: "+session.Upgrade+"\r\n\r\n"); err != nil {
			peerClosed <- err
			return
		}
		// A failure-only watchdog: the client's close is the event under test.
		_ = conn.SetReadDeadline(time.Now().Add(time.Minute)) //nolint:errcheck // A closed connection fails the read that follows.
		_, err = conn.Read(make([]byte, 1))
		peerClosed <- err
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	conn, _, err := OpenHandoffImport(ctx, sessionTarget(t, srv), "demo-lab_data", "00112233445566ff")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if body := <-bodies; body != `{"attempt":"00112233445566ff"}` {
		t.Fatalf("body %s, want the attempt it was given", body)
	}
	cancel()
	if err := <-peerClosed; err != io.EOF {
		t.Fatalf("the agent's read after the cancel = %v, want EOF", err)
	}
	if _, err := conn.Write([]byte("x")); err == nil {
		t.Fatal("the connection took a write after the cancel")
	}
}
