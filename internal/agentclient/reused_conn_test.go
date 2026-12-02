package agentclient

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// countingConn is the client's end of a pipe. It counts the bytes written once armed, and closes done when the transport
// closes it.
type countingConn struct {
	net.Conn
	armed   atomic.Bool
	written atomic.Int64
	once    sync.Once
	done    chan struct{}
}

func (c *countingConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	if c.armed.Load() {
		c.written.Add(int64(n))
	}
	return n, err
}

func (c *countingConn) Close() error {
	c.once.Do(func() { close(c.done) })
	return c.Conn.Close()
}

// pipeClient is a real agent client whose every dial is a net.Pipe; serve(n, peer) answers connection n (from 1). conn(n)
// returns the client's end of connection n, dials how many were made, and closeAll releases every pipe so the bubble's
// goroutines end.
type pipeClient struct {
	*http.Client
	mu    sync.Mutex
	conns []*countingConn
	peers []net.Conn
}

func newPipeClient(serve func(n int, peer net.Conn)) *pipeClient {
	p := &pipeClient{Client: NewHTTPClient()}
	p.Transport.(*http.Transport).DialContext = func(context.Context, string, string) (net.Conn, error) {
		c, peer := net.Pipe()
		cc := &countingConn{Conn: c, done: make(chan struct{})}
		p.mu.Lock()
		p.conns = append(p.conns, cc)
		p.peers = append(p.peers, peer)
		n := len(p.conns)
		p.mu.Unlock()
		go serve(n, peer)
		return cc, nil
	}
	return p
}

func (p *pipeClient) conn(n int) *countingConn {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.conns[n-1]
}

func (p *pipeClient) dials() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.conns)
}

func (p *pipeClient) closeAll() {
	p.CloseIdleConnections()
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, peer := range p.peers {
		peer.Close() //nolint:errcheck // Teardown only releases the fixture's goroutines; a pipe close cannot fail meaningfully.
	}
}

// answerGET answers a GET with 200 and a short body, keeping the connection open for the next request.
func answerGET(peer net.Conn) error {
	_, err := io.WriteString(peer, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\n{}")
	return err
}

// arrivedPost is a POST the agent read whole: on which connection, when, and its body.
type arrivedPost struct {
	conn int
	at   time.Duration
	body string
}

// The F6 case of review round 2: the admission after a GET goes out on the reused connection, and the agent reads it whole and
// closes without answering. The transport reports that as EOF (go1.25.8 net/http/transport.go:2295), so the same bytes are
// sent again, and when every answer is lost the change ends as a lost answer.
func TestSendChangeResendsAPostTheAgentClosedOnAReusedConnection(t *testing.T) {
	for _, tc := range []struct {
		name     string
		answered int // the POST, from 1, that gets an answer; 0 for none
	}{
		{"answered on the resend", 2},
		{"every answer lost", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				var mu sync.Mutex
				var posts []arrivedPost
				client := newPipeClient(func(n int, peer net.Conn) {
					br := bufio.NewReader(peer)
					for {
						req, err := http.ReadRequest(br)
						if err != nil {
							return
						}
						body, err := io.ReadAll(req.Body)
						if err != nil {
							return
						}
						if req.Method == http.MethodGet {
							if answerGET(peer) != nil {
								return
							}
							continue
						}
						mu.Lock()
						posts = append(posts, arrivedPost{conn: n, at: time.Since(start), body: string(body)})
						answer := len(posts) == tc.answered
						mu.Unlock()
						if !answer {
							peer.Close() //nolint:errcheck // Closing without an answer is the lost answer this fixture makes.
							return
						}
						if _, err := io.WriteString(peer, "HTTP/1.1 202 Accepted\r\nContent-Length: 22\r\n\r\n{\"operation_id\":\"op1\"}"); err != nil {
							return
						}
					}
				})
				defer client.closeAll()
				ctx := t.Context()
				base := &url.URL{Scheme: "http", Host: "agent.invalid"}
				if r, err := DoResult(ctx, client.Client, base, "/v1/", "tok", "GET", "lock", "", nil); err != nil || r.Status != http.StatusOK {
					t.Fatalf("lock GET: %d %v", r.Status, err)
				}
				payload := []byte(`{"app":"api","request_id":"r1"}`)
				r, err := SendChange(ctx, "r1", func() (Result, error) {
					return DoResult(ctx, client.Client, base, "/v1/", "tok", "POST", "restart", "", payload)
				})
				mu.Lock()
				got := slices.Clone(posts)
				mu.Unlock()
				want := []arrivedPost{{1, 0, string(payload)}, {2, time.Second, string(payload)}}
				if tc.answered == 0 {
					want = append(want, arrivedPost{3, 3 * time.Second, string(payload)})
				}
				if !slices.Equal(got, want) {
					t.Fatalf("POSTs %+v, want %+v (the first on the reused connection 1)", got, want)
				}
				var lost *LostAnswerError
				switch {
				case tc.answered != 0 && (err != nil || r.Status != http.StatusAccepted):
					t.Fatalf("result %d %q: %v, want the 202", r.Status, r.Data, err)
				case tc.answered == 0 && (!errors.As(err, &lost) || lost.RequestID != "r1" || !errors.Is(err, io.EOF)):
					t.Fatalf("error %#v, want a LostAnswerError for r1 wrapping EOF", err)
				}
			})
		})
	}
}

// The guard for the other ordering. In go1.25.8, net/http sets "http: server closed idle connection" (errServerClosedIdle,
// transport.go:1013) only in readLoopPeekFailLocked (transport.go:2427, 2435), which readLoop calls only while
// numExpectedResponses == 0 (transport.go:2281-2283). persistConn.roundTrip increments numExpectedResponses
// (transport.go:2753) before it hands the request to the write loop (transport.go:2807). So this error means the agent closed
// the idle connection before the request was expected, and none of it was written: the agent saw nothing. It is sent once and
// is not a lost answer, so no recovery id is printed (callers print one only for a LostAnswerError). If a Go upgrade starts
// returning this error after a write, the byte count here fails.
func TestSendChangeSendsOnceWhenTheAgentClosedAnIdleConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		closeIdle := make(chan struct{})
		client := newPipeClient(func(n int, peer net.Conn) {
			req, err := http.ReadRequest(bufio.NewReader(peer))
			if err != nil || req.Method != http.MethodGet || answerGET(peer) != nil {
				return
			}
			<-closeIdle
			peer.Close() //nolint:errcheck // The agent closing its idle connection is what this fixture makes.
		})
		defer client.closeAll()
		base := &url.URL{Scheme: "http", Host: "agent.invalid"}
		if r, err := DoResult(t.Context(), client.Client, base, "/v1/", "tok", "GET", "lock", "", nil); err != nil || r.Status != http.StatusOK {
			t.Fatalf("lock GET: %d %v", r.Status, err)
		}
		idle := client.conn(1)
		idle.armed.Store(true)
		reused, gotConns := false, 0
		// The idle connection is handed to the POST; the agent's close is seen before the POST is expected. Only the first
		// connection is held up, so a regression that resends fails the assertions below instead of the fixture.
		ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
			if gotConns++; gotConns > 1 {
				return
			}
			reused = info.Reused
			close(closeIdle)
			<-idle.done
		}})
		sends := 0
		_, err := SendChange(ctx, "r1", func() (Result, error) {
			sends++
			return DoResult(ctx, client.Client, base, "/v1/", "tok", "POST", "restart", "", []byte(`{"request_id":"r1"}`))
		})
		innermost := err
		for u := errors.Unwrap(innermost); u != nil; u = errors.Unwrap(u) {
			innermost = u
		}
		if !reused || innermost == nil || innermost.Error() != "http: server closed idle connection" {
			t.Fatalf("reused=%t error %v; want the server-closed-idle error on the reused connection", reused, err)
		}
		if sends != 1 || client.dials() != 1 || idle.written.Load() != 0 || time.Since(start) != 0 || errors.As(err, new(*LostAnswerError)) {
			t.Fatalf("%d sends, %d dials, %d bytes written, %v elapsed, error %#v; want one send, nothing written, no wait, not a lost answer",
				sends, client.dials(), idle.written.Load(), time.Since(start), err)
		}
	})
}
