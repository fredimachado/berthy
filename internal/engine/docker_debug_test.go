package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"kedgr/internal/logctx"
	"kedgr/internal/logs"
)

type dockerDebugRecord struct {
	Message     string `json:"msg"`
	Level       string `json:"level"`
	Method      string `json:"method"`
	Endpoint    string `json:"endpoint"`
	Status      *int   `json:"status"`
	Duration    *int64 `json:"duration_ms"`
	Project     string `json:"project"`
	Environment string `json:"environment"`
	OperationID string `json:"operation_id"`
	Kind        string `json:"operation_kind"`
	Actor       string `json:"actor"`
}

func dockerDebugContext(ctx context.Context, output io.Writer, level slog.Level) context.Context {
	logger := slog.New(slog.NewJSONHandler(output, &slog.HandlerOptions{Level: level})).With(
		"project", "shop", "environment", "lab", "operation_id", "op123", "operation_kind", "deploy", "actor", "admin",
	)
	return logctx.With(ctx, logger)
}

type dockerDebugCall struct {
	method, endpoint string
	status           int
}

func requireDockerDebugCalls(t *testing.T, output *bytes.Buffer, want ...dockerDebugCall) {
	t.Helper()
	var records []dockerDebugRecord
	dec := json.NewDecoder(bytes.NewReader(output.Bytes()))
	for {
		var record dockerDebugRecord
		if err := dec.Decode(&record); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatalf("decode Docker record: %v", err)
		}
		records = append(records, record)
	}
	if len(records) != len(want) {
		t.Fatalf("got %d Docker records, want %d: %s", len(records), len(want), output)
	}
	for i, record := range records {
		call := want[i]
		if record.Message != "docker call" || record.Level != "DEBUG" || record.Method != call.method ||
			record.Endpoint != call.endpoint || record.Status == nil || *record.Status != call.status ||
			record.Duration == nil || *record.Duration < 0 {
			t.Errorf("Docker record %d does not match %+v: %s", i, call, output)
		}
		if record.Project != "shop" || record.Environment != "lab" || record.OperationID != "op123" ||
			record.Kind != "deploy" || record.Actor != "admin" {
			t.Errorf("Docker record %d lost caller identity: %s", i, output)
		}
	}
}

func TestDockerDebugRecordsEachCallOnce(t *testing.T) {
	for _, level := range []slog.Level{slog.LevelDebug, slog.LevelInfo} {
		t.Run(level.String(), func(t *testing.T) {
			d := newFakeDocker(t, map[string]http.HandlerFunc{
				"GET /v1.44/info": jsonReply(200, `{"Name":"test"}`),
				"GET /v1.44/events": func(w http.ResponseWriter, r *http.Request) {
					io.WriteString(w, `{"Type":"container","Action":"start"}`+"\n")
					w.(http.Flusher).Flush()
					<-r.Context().Done()
				},
				"GET /v1.44/containers/c1/json":    jsonReply(200, `{"Config":{"Tty":true}}`),
				"GET /v1.44/containers/c1/logs":    jsonReply(200, "container output"),
				"POST /v1.44/containers/c1/attach": switchTo(t, echo),
				"POST /v1.44/containers/c2/attach": jsonReply(404, `{"message":"missing container"}`),
			})
			var output bytes.Buffer
			ctx, cancel := context.WithCancel(dockerDebugContext(t.Context(), &output, level))
			defer cancel()
			var info struct{ Name string }
			if err := d.engine.get(ctx, "/info", &info); err != nil || info.Name != "test" {
				t.Fatalf("get info: %+v, %v", info, err)
			}
			eventFeed, err := d.engine.openEvents(ctx, time.Time{}, time.Time{}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer eventFeed.Close()
			if event, err := eventFeed.Next(); err != nil || event.Action != "start" {
				t.Fatalf("first event: %+v, %v", event, err)
			}
			if strings.Contains(output.String(), `"endpoint":"/events"`) {
				t.Error("logged the event feed before it closed")
			}
			if err := eventFeed.Close(); err != nil {
				t.Fatal(err)
			}
			if err := eventFeed.Close(); err != nil {
				t.Fatal(err)
			}
			stream, tty, err := d.engine.Open(ctx, "c1", logs.OpenOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Close()
			body, err := io.ReadAll(stream)
			if err != nil || !tty || string(body) != "container output" {
				t.Fatalf("container logs: %q, tty %v, %v", body, tty, err)
			}
			if strings.Contains(output.String(), `"endpoint":"/containers/{id}/logs"`) {
				t.Error("logged the container response before it closed")
			}
			if err := stream.Close(); err != nil {
				t.Fatal(err)
			}
			session, err := d.engine.AttachSession(ctx, "c1")
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			var ping [4]byte
			if _, err := session.Write([]byte("ping")); err != nil {
				t.Fatal(err)
			}
			if _, err := io.ReadFull(session, ping[:]); err != nil || string(ping[:]) != "ping" {
				t.Fatalf("upgraded response: %q, %v", ping, err)
			}
			if count := strings.Count(output.String(), `"endpoint":"/containers/{id}/attach"`); level == slog.LevelDebug && count != 1 {
				t.Errorf("got %d handshake records before closing the upgraded connection, want one", count)
			}
			if err := session.Close(); err != nil {
				t.Fatal(err)
			}
			var status *StatusError
			if _, err := d.engine.AttachSession(ctx, "c2"); !errors.As(err, &status) || status.Code != http.StatusNotFound {
				t.Fatalf("upgrade refusal: %v", err)
			}
			unavailable := newTestEngine(func(context.Context) (net.Conn, error) { return nil, errors.New("fixture dial failure") })
			if err := unavailable.get(ctx, "/version", &info); err == nil {
				t.Fatal("HTTP dial unexpectedly succeeded")
			}
			if _, err := unavailable.AttachSession(ctx, "c3"); err == nil {
				t.Fatal("upgrade dial unexpectedly succeeded")
			}
			if level == slog.LevelInfo {
				requireDockerDebugCalls(t, &output)
				return
			}
			requireDockerDebugCalls(t, &output,
				dockerDebugCall{"GET", "/info", 200},
				dockerDebugCall{"GET", "/events", 200},
				dockerDebugCall{"GET", "/containers/{id}/json", 200},
				dockerDebugCall{"GET", "/containers/{id}/logs", 200},
				dockerDebugCall{"POST", "/containers/{id}/attach", 101},
				dockerDebugCall{"POST", "/containers/{id}/attach", 404},
				dockerDebugCall{"GET", "/version", 0},
				dockerDebugCall{"POST", "/containers/{id}/attach", 0},
			)
		})
	}
}

func TestInspectImageLogsNamespacedEndpoint(t *testing.T) {
	const ref = "registry/team/web:v1"
	const escaped = "registry%2Fteam%2Fweb:v1"
	e := fakeEngine(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" || r.URL.EscapedPath() != "/v1.44/images/"+escaped+"/json" {
			t.Errorf("unexpected inspect request: %s %s", r.Method, r.URL.EscapedPath())
		}
		return response(200, `{"Id":"sha256:fixture"}`), nil
	})
	var output bytes.Buffer
	ctx := dockerDebugContext(t.Context(), &output, slog.LevelDebug)
	if image, err := e.InspectImage(ctx, ref); err != nil || image.ID != "sha256:fixture" {
		t.Fatalf("inspect image: %+v, %v", image, err)
	}
	requireDockerDebugCalls(t, &output, dockerDebugCall{"GET", "/images/{ref}/json", 200})
	for _, private := range []string{"unknown", "registry", ref, escaped} {
		if strings.Contains(output.String(), private) {
			t.Errorf("the image record contains %q", private)
		}
	}
}

func TestDockerDebugOmitsWireData(t *testing.T) {
	const pathData = "private-path-marker"
	const query = "private-query-marker"
	const credential = "private-auth-marker"
	const requestBody = "private-request-marker"
	const responseBody = "private-response-marker"
	const transportErr = "private-transport-marker"
	var wireAuth string
	e := fakeEngine(func(r *http.Request) (*http.Response, error) {
		if r.Method == "GET" {
			return nil, errors.New(transportErr)
		}
		body, err := io.ReadAll(r.Body)
		wireAuth = r.Header.Get("X-Registry-Auth")
		if err != nil || string(body) != requestBody || wireAuth == "" || r.URL.Query().Get("secret") != query {
			t.Error("the fixture did not send the expected wire data")
		}
		return response(200, responseBody), nil
	})
	var output bytes.Buffer
	ctx := dockerDebugContext(t.Context(), &output, slog.LevelDebug)
	resp, err := e.request(ctx, "POST", "/services/"+url.PathEscape(pathData)+"/update?secret="+url.QueryEscape(query),
		[]byte(requestBody), &RegistryAuth{Password: credential}, clientDeadline)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || string(body) != responseBody {
		t.Fatalf("response: %q, %v", body, err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if err := e.get(ctx, "/unclassified/"+pathData, nil); err == nil || !strings.Contains(err.Error(), transportErr) {
		t.Fatalf("caller did not receive the transport error: %v", err)
	}
	requireDockerDebugCalls(t, &output, dockerDebugCall{"POST", "/services/{id}/update", 200}, dockerDebugCall{"GET", "unknown", 0})
	for _, marker := range []string{pathData, query, credential, wireAuth, requestBody, responseBody, transportErr} {
		if strings.Contains(output.String(), marker) {
			t.Errorf("wire data %q reached the Docker log", marker)
		}
	}
}
