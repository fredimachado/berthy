// Package swarmjoin transfers a Swarm join token only wrapped for one joining run.
package swarmjoin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"

	"kedgr/internal/keywrap"
)

// Client talks directly to the local Docker socket supplied by its caller.
type Client struct {
	dial func(context.Context) (net.Conn, error)
}

func New(dial func(context.Context) (net.Conn, error)) *Client {
	return &Client{dial: dial}
}

// JoinKey replaces an aborted run's key and returns only the fresh public line.
// The caller supplies a private directory, /run/kedgr in production.
func JoinKey(path string) ([]byte, error) {
	p, err := keywrap.Generate()
	if err != nil {
		return nil, errors.New("could not generate the join key")
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("could not replace the join key")
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, errors.New("could not create the join key")
	}
	der := p.PrivateBytes()
	defer clear(der)
	_, writeErr := f.Write(der)
	if writeErr == nil {
		writeErr = f.Sync()
	}
	closeErr := f.Close()
	if writeErr != nil || closeErr != nil {
		_ = os.Remove(path) //nolint:errcheck // The failed key write already determines the result.
		return nil, errors.New("could not write the join key")
	}
	return p.PublicLine(), nil
}

// completeLine accepts one optional LF or CRLF immediately before the end marker.
func completeLine(r io.Reader) ([]byte, error) {
	const maxFrame = 1024 + len(keywrap.SecretEnd)
	raw, err := io.ReadAll(io.LimitReader(r, int64(maxFrame)+1))
	defer clear(raw)
	line, complete := bytes.CutSuffix(raw, []byte(keywrap.SecretEnd))
	if err != nil || !complete || len(raw) > maxFrame {
		return nil, errors.New("invalid join input")
	}
	if bytes.HasSuffix(line, []byte("\n")) {
		line = bytes.TrimSuffix(line, []byte("\n"))
		line = bytes.TrimSuffix(line, []byte("\r"))
	}
	if len(line) == 0 || bytes.ContainsAny(line, "\r\n\x00") {
		return nil, errors.New("invalid join input")
	}
	return bytes.Clone(line), nil
}

func validRole(role string) bool { return role == "worker" || role == "manager" }

type swarm struct {
	Version    struct{ Index *uint64 }
	Spec       json.RawMessage
	JoinTokens struct{ Worker, Manager string }
}

// JoinToken reads a complete public line before fetching and wrapping the requested token.
func (c *Client) JoinToken(ctx context.Context, role string, input io.Reader) ([]byte, error) {
	if !validRole(role) {
		return nil, errors.New("invalid Swarm role")
	}
	pub, err := completeLine(input)
	if err != nil {
		return nil, err
	}
	if _, err := keywrap.ParsePublicLine(pub); err != nil {
		return nil, errors.New("invalid join public key")
	}
	s, err := c.readSwarm(ctx)
	if err != nil {
		return nil, err
	}
	tokenText := s.JoinTokens.Worker
	if role == "manager" {
		tokenText = s.JoinTokens.Manager
	}
	token := []byte(tokenText)
	defer clear(token)
	if len(token) < 1 || len(token) > 256 || bytes.ContainsAny(token, "\r\n\x00") {
		return nil, errors.New("invalid Swarm join token")
	}
	wrapped, err := keywrap.WrapSecret(pub, token)
	if err != nil {
		return nil, errors.New("could not wrap the Swarm join token")
	}
	return wrapped, nil
}

// Join consumes the private key even when input is incomplete or Docker refuses the join.
func (c *Client) Join(ctx context.Context, path, advertise, manager string, input io.Reader) error {
	f, err := os.Open(path)
	if err != nil {
		return errors.New("could not read the join key")
	}
	der, readErr := io.ReadAll(io.LimitReader(f, 4097))
	defer clear(der)
	closeErr := f.Close()
	removeErr := os.Remove(path)
	if readErr != nil || closeErr != nil || removeErr != nil || len(der) > 4096 {
		return errors.New("could not consume the join key")
	}
	p, err := keywrap.ParsePrivate(der)
	if err != nil {
		return errors.New("invalid join key")
	}
	answer, err := completeLine(input)
	if err != nil {
		return err
	}
	token, err := p.UnwrapSecret(answer)
	if err != nil {
		return errors.New("could not unwrap the Swarm join token")
	}
	defer clear(token)
	quoted, err := json.Marshal(string(token))
	if err != nil {
		return errors.New("could not encode the Swarm join token")
	}
	defer clear(quoted)
	body, err := json.Marshal(struct {
		ListenAddr    string
		AdvertiseAddr string
		DataPathAddr  string
		RemoteAddrs   []string
		JoinToken     json.RawMessage
	}{advertise, advertise, advertise, []string{net.JoinHostPort(manager, "2377")}, quoted})
	if err != nil {
		return errors.New("could not encode the Swarm join request")
	}
	defer clear(body)
	if _, err := c.request(ctx, http.MethodPost, "/swarm/join", body); err != nil {
		return errors.New("could not join the Swarm")
	}
	return nil
}

// Rotate keeps the current Swarm spec and rotates only the requested role's token.
func (c *Client) Rotate(ctx context.Context, role string) error {
	if !validRole(role) {
		return errors.New("invalid Swarm role")
	}
	s, err := c.readSwarm(ctx)
	if err != nil {
		return err
	}
	if s.Version.Index == nil || len(s.Spec) == 0 || s.Spec[0] != '{' {
		return errors.New("invalid Swarm rotation response")
	}
	flag := "rotateWorkerToken"
	if role == "manager" {
		flag = "rotateManagerToken"
	}
	path := "/swarm/update?version=" + strconv.FormatUint(*s.Version.Index, 10) + "&" + flag + "=true"
	if _, err := c.request(ctx, http.MethodPost, path, s.Spec); err != nil {
		return errors.New("could not rotate the Swarm join token")
	}
	return nil
}

// Leave asks Docker to leave without forcing a manager out of the cluster.
func (c *Client) Leave(ctx context.Context) error {
	if _, err := c.request(ctx, http.MethodPost, "/swarm/leave", nil); err != nil {
		return errors.New("could not leave the Swarm")
	}
	return nil
}

func (c *Client) readSwarm(ctx context.Context) (swarm, error) {
	var s swarm
	raw, err := c.request(ctx, http.MethodGet, "/swarm", nil)
	defer clear(raw)
	if err != nil || json.Unmarshal(raw, &s) != nil {
		return swarm{}, errors.New("could not read the Swarm")
	}
	return s, nil
}

func (c *Client) request(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	failure := errors.New("docker request failed")
	if c == nil || c.dial == nil {
		return nil, failure
	}
	tr := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return c.dial(ctx)
	}}
	defer tr.CloseIdleConnections()
	h := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, method, "http://docker"+path, bytes.NewReader(body))
	if err != nil {
		return nil, failure
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := h.Do(req)
	if err != nil {
		return nil, failure
	}
	defer res.Body.Close() //nolint:errcheck // The response status and body read determine success.
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusNoContent {
		return nil, failure
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, (64<<10)+1))
	if err != nil || len(raw) > 64<<10 {
		clear(raw)
		return nil, failure
	}
	if method != http.MethodGet {
		clear(raw)
		return nil, nil
	}
	return raw, nil
}
