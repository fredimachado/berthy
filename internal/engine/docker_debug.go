package engine

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"berthy/internal/logctx"
)

var dockerAPIVersion = regexp.MustCompile(`^v[0-9]+\.[0-9]+$`)

// These are the Docker routes used by the engine. A * matches one escaped path segment.
var dockerEndpoints = map[string]string{
	"containers/json":     "/containers/json",
	"containers/create":   "/containers/create",
	"containers/*":        "/containers/{id}",
	"containers/*/attach": "/containers/{id}/attach",
	"containers/*/exec":   "/containers/{id}/exec",
	"containers/*/json":   "/containers/{id}/json",
	"containers/*/logs":   "/containers/{id}/logs",
	"containers/*/resize": "/containers/{id}/resize",
	"containers/*/start":  "/containers/{id}/start",
	"containers/*/stats":  "/containers/{id}/stats",
	"containers/*/stop":   "/containers/{id}/stop",
	"containers/*/wait":   "/containers/{id}/wait",
	"distribution/*/json": "/distribution/{ref}/json",
	"events":              "/events",
	"exec/*/json":         "/exec/{id}/json",
	"exec/*/resize":       "/exec/{id}/resize",
	"exec/*/start":        "/exec/{id}/start",
	"images/create":       "/images/create",
	"images/json":         "/images/json",
	"images/*":            "/images/{ref}",
	"images/*/json":       "/images/{ref}/json",
	"info":                "/info",
	"networks":            "/networks",
	"networks/*":          "/networks/{id}",
	"services":            "/services",
	"services/create":     "/services/create",
	"services/*":          "/services/{id}",
	"services/*/update":   "/services/{id}/update",
	"system/df":           "/system/df",
	"tasks":               "/tasks",
	"version":             "/version",
	"volumes":             "/volumes",
	"volumes/create":      "/volumes/create",
	"volumes/*":           "/volumes/{name}",
}

func dockerEndpoint(escapedPath string) string {
	path, ok := strings.CutPrefix(escapedPath, "/")
	if !ok {
		return "unknown"
	}
	resource, rest, _ := strings.Cut(path, "/")
	if dockerAPIVersion.MatchString(resource) {
		path = rest
		resource, rest, _ = strings.Cut(path, "/")
	}
	if endpoint := dockerEndpoints[path]; endpoint != "" {
		return endpoint
	}
	name, action, hasAction := strings.Cut(rest, "/")
	if name != "" {
		pattern := resource + "/*"
		if hasAction {
			pattern += "/" + action
		}
		if endpoint := dockerEndpoints[pattern]; endpoint != "" {
			return endpoint
		}
	}
	return "unknown"
}

func doDocker(client *http.Client, req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	logger := logctx.From(ctx, nil)
	if !logger.Enabled(ctx, slog.LevelDebug) {
		return client.Do(req)
	}
	method := req.Method
	endpoint := dockerEndpoint(req.URL.EscapedPath())
	started := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		logDockerCall(ctx, logger, method, endpoint, 0, started)
		return resp, err
	}
	status := resp.StatusCode
	resp.Body = &timedBody{ReadCloser: resp.Body, report: func() {
		logDockerCall(ctx, logger, method, endpoint, status, started)
	}}
	return resp, nil
}

func logDockerCall(ctx context.Context, logger *slog.Logger, method, endpoint string, status int, started time.Time) {
	logger.DebugContext(ctx, "docker call", "method", method, "endpoint", endpoint, "status", status, "duration_ms", time.Since(started).Milliseconds())
}

// timedBody measures the lifetime of the response, including streaming reads.
type timedBody struct {
	io.ReadCloser
	report func()
	once   sync.Once
}

func (b *timedBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(b.report)
	return err
}
