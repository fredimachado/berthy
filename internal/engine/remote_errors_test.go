package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"kedgr/internal/logs"
)

// syntheticSecret stands for anything a node might send back: a token, or text it should not have.
const syntheticSecret = "SYNTHETIC-n0de-t0ken"

// A remote request that gets a malformed response, or a body it cannot parse, fails with fixed text: net/http quotes a
// malformed status line, and that text never reaches the error or the log. A canceled request still reads as canceled.
func TestRemoteTransportErrorsHaveFixedText(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newPipeListener()
		serveOn(t, l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1.44/containers/c1/json":
				io.WriteString(w, `{"Config":{"Tty":false}}`) //nolint:errcheck // The client's decode determines the result.
			case "/v1.44/containers/c2/json":
				io.WriteString(w, `{"Config": `+syntheticSecret+`}`) //nolint:errcheck // The client's decode determines the result.
			default:
				conn, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					return
				}
				io.WriteString(conn, syntheticSecret+" 200 OK\r\n\r\n") //nolint:errcheck // The client's parse determines the result.
				conn.Close()                                            //nolint:errcheck // The response ends here.
			}
		}))
		h := newRemoteHost(Remote{NodeID: "n2", Token: nodeToken}, l.connect)
		t.Cleanup(h.http.CloseIdleConnections)
		var log bytes.Buffer
		ctx := dockerDebugContext(t.Context(), &log, slog.LevelDebug)
		check := func(name string, err error, want string) {
			t.Helper()
			if err == nil || err.Error() != want {
				t.Errorf("%s: %v, want %q", name, err, want)
			}
		}
		_, err := h.Info(ctx)
		check("get", err, "Docker unavailable")
		_, err = h.Events(ctx, time.Time{}, EventFilter{})
		check("live events", err, "Docker unavailable")
		_, _, err = h.Open(ctx, "c1", logs.OpenOptions{Follow: true})
		check("Open", err, "Docker unavailable")
		_, _, err = h.Open(ctx, "c2", logs.OpenOptions{})
		check("a body it cannot parse", err, "invalid Docker response")
		if strings.Contains(log.String(), syntheticSecret) {
			t.Errorf("the log holds what the node sent: %s", log.String())
		}
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := h.Info(canceled); !errors.Is(err, context.Canceled) {
			t.Errorf("a canceled get: %v, want context.Canceled", err)
		}
		if _, err := h.Events(canceled, time.Time{}, EventFilter{}); !errors.Is(err, context.Canceled) {
			t.Errorf("canceled live events: %v, want context.Canceled", err)
		}
	})
}
