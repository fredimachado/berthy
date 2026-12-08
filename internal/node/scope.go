package node

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"kedgr/internal/dockername"
	"kedgr/internal/engine"
	"kedgr/internal/nodeproto"
)

// composeProjectLabel is the label Compose puts on every object of a project.
const composeProjectLabel = "com.docker.compose.project"

// Why a scoped request is not forwarded. A *notFound is Docker's own 404, which the caller receives as Docker sent it.
var (
	errUnreachable = errors.New("docker cannot be read")
	errNotKedgrs   = errors.New("the object is not Kedgr's")
)

// notFound is Docker's 404 for an inspected object.
type notFound struct {
	contentType string
	body        []byte
}

func (*notFound) Error() string { return "docker has no such object" }

// answerUnscoped answers a scoped request the node does not forward: Docker's 404 as Docker sent it, 502 with an empty
// body when Docker cannot be read, and 403 scope for anything else.
func answerUnscoped(w http.ResponseWriter, err error) {
	var missing *notFound
	switch {
	case errors.As(err, &missing):
		if missing.contentType != "" {
			w.Header().Set("Content-Type", missing.contentType)
		}
		w.WriteHeader(http.StatusNotFound)
		w.Write(missing.body) //nolint:errcheck // the status is written; a client that stops reading loses only this answer
	case errors.Is(err, errUnreachable):
		w.WriteHeader(http.StatusBadGateway)
	default:
		refuse(w, http.StatusForbidden, nodeproto.FaultScope)
	}
}

// scoped checks a matched request against its route's scope and answers the request to forward. A request naming a
// container, an exec or a volume is forwarded with that {id} replaced by the full ID Docker's inspect answered, so it acts
// on the object the node checked.
func (n *node) scoped(r *http.Request, route nodeproto.Route, id string) (*http.Request, error) {
	switch route.Scope {
	case nodeproto.ScopeContainer, nodeproto.ScopeExec, nodeproto.ScopeVolume:
		full, err := n.owned(r.Context(), route.Scope, id)
		if err != nil {
			return nil, err
		}
		return withID(r, route, full), nil
	}
	return r, nil
}

// owned answers the full ID of the container, exec or volume id when it is Kedgr's. An exec is Kedgr's when its container
// is.
func (n *node) owned(ctx context.Context, s nodeproto.Scope, id string) (string, error) {
	switch s {
	case nodeproto.ScopeContainer:
		return n.ownedContainer(ctx, id)
	case nodeproto.ScopeExec:
		var exec struct {
			ID          string
			ContainerID string
		}
		if err := n.inspect(ctx, "/v1.44/exec/"+url.PathEscape(id)+"/json", &exec); err != nil {
			return "", err
		}
		if !dockername.Valid(exec.ID) || !dockername.Valid(exec.ContainerID) {
			return "", errNotKedgrs
		}
		if _, err := n.ownedContainer(ctx, exec.ContainerID); err != nil {
			return "", err
		}
		return exec.ID, nil
	case nodeproto.ScopeVolume:
		return n.ownedVolume(ctx, id)
	}
	return "", errNotKedgrs
}

func (n *node) ownedContainer(ctx context.Context, id string) (string, error) {
	var c struct {
		ID     string `json:"Id"`
		Config struct{ Labels map[string]string }
	}
	if err := n.inspect(ctx, "/v1.44/containers/"+url.PathEscape(id)+"/json", &c); err != nil {
		return "", err
	}
	if !dockername.Valid(c.ID) || !n.kedgrs(c.Config.Labels) {
		return "", errNotKedgrs
	}
	return c.ID, nil
}

func (n *node) ownedVolume(ctx context.Context, name string) (string, error) {
	var v struct {
		Name   string
		Labels map[string]string
	}
	if err := n.inspect(ctx, "/v1.44/volumes/"+url.PathEscape(name), &v); err != nil {
		return "", err
	}
	if !dockername.Valid(v.Name) || !n.kedgrs(v.Labels) {
		return "", errNotKedgrs
	}
	return v.Name, nil
}

// kedgrs reports whether an object with labels is Kedgr's on this node: it carries Kedgr's scope labels, or it belongs to
// a Compose project P that Compose would accept and whose directory exists under the Compose root (plan §2.8).
func (n *node) kedgrs(labels map[string]string) bool {
	if nodeproto.Kedgrs(labels) {
		return true
	}
	p := labels[composeProjectLabel]
	if !engine.ValidComposeProject(p) {
		return false
	}
	info, err := os.Stat(filepath.Join(n.composeRoot, p))
	return err == nil && info.IsDir()
}

// inspect reads one object from Docker, in one round trip, into v. Docker's 404 is a *notFound; any other answer that is
// not 200 with exactly one JSON value is errNotKedgrs, because it cannot show that the object is Kedgr's.
func (n *node) inspect(ctx context.Context, escapedPath string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker"+escapedPath, nil)
	if err != nil {
		return errNotKedgrs
	}
	resp, err := n.docker.RoundTrip(req)
	if err != nil {
		return errUnreachable
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		if !decodeOne(resp.Body, v) {
			return errNotKedgrs
		}
		return nil
	case http.StatusNotFound:
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return errUnreachable
		}
		return &notFound{contentType: resp.Header.Get("Content-Type"), body: body}
	}
	return errNotKedgrs
}

// idSegment is nodeproto's path segment for the object a route names.
const idSegment = "{id}"

// withID is r with its {id} segment replaced by full. A container, exec or volume route's other segments are literal and
// unescaped, and full is a valid Docker identifier, so the path needs no escaping; the query is unchanged.
func withID(r *http.Request, route nodeproto.Route, full string) *http.Request {
	segs := strings.Split(strings.TrimPrefix(r.URL.EscapedPath(), "/"), "/")
	i := slices.Index(route.Path, idSegment)
	if route.Version != "" {
		i++
	}
	segs[i] = full
	u := *r.URL
	u.Path, u.RawPath = "/"+strings.Join(segs, "/"), ""
	out := r.WithContext(r.Context())
	out.URL = &u
	return out
}
