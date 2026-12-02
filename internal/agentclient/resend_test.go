package agentclient

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"slices"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

// A change whose first answer never comes is sent again, with the same bytes, after the header timeout and one backoff.
func TestSendChangeResendsAfterResponseHeaderTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		client := NewHTTPClient()
		transport := client.Transport.(*http.Transport)
		type peerResult struct {
			body []byte
			err  error
		}
		var peers []net.Conn
		var results []chan peerResult
		var dials []time.Duration
		transport.DialContext = func(context.Context, string, string) (net.Conn, error) {
			c, peer := net.Pipe()
			answer := len(peers) > 0
			peers = append(peers, peer)
			dials = append(dials, time.Since(start))
			result := make(chan peerResult, 1)
			results = append(results, result)
			go func() {
				var r peerResult
				req, err := http.ReadRequest(bufio.NewReader(peer))
				if err == nil {
					r.body, err = io.ReadAll(req.Body)
				}
				if err == nil && answer {
					_, err = io.WriteString(peer, "HTTP/1.1 202 Accepted\r\nContent-Type: application/json\r\nContent-Length: 22\r\n\r\n{\"operation_id\":\"op1\"}")
				}
				if err == nil && !answer {
					// Admitted, answer lost: say nothing until the client gives up and closes.
					var b [1]byte
					_, readErr := peer.Read(b[:])
					if readErr == nil {
						err = errors.New("client sent bytes after its request")
					}
				}
				r.err = err
				result <- r
			}()
			return c, nil
		}
		defer func() {
			client.CloseIdleConnections()
			for _, peer := range peers {
				peer.Close()
			}
		}()
		base := &url.URL{Scheme: "http", Host: "agent.invalid"}
		payload := []byte(`{"app":"api","request_id":"r1"}`)
		ctx := t.Context()
		r, err := SendChange(ctx, "r1", func() (Result, error) {
			return DoResult(ctx, client, base, "/v1/", "tok", "POST", "restart", "", payload)
		})
		if err != nil || r.Status != http.StatusAccepted || string(r.Data) != `{"operation_id":"op1"}` {
			t.Fatalf("result %d %q: %v", r.Status, r.Data, err)
		}
		if len(results) != 2 {
			t.Fatalf("%d connections, want 2", len(results))
		}
		var bodies [][]byte
		for i, result := range results {
			got := <-result
			if got.err != nil {
				t.Fatalf("peer %d: %v", i+1, got.err)
			}
			bodies = append(bodies, got.body)
		}
		if string(bodies[0]) != string(payload) || string(bodies[1]) != string(payload) {
			t.Fatalf("bodies %q, want both %q", bodies, payload)
		}
		if want := []time.Duration{0, 21 * time.Second}; !slices.Equal(dials, want) {
			t.Fatalf("dials at %v, want %v", dials, want)
		}
	})
}

func lostSend(calls *[]time.Duration) func() (Result, error) {
	start := time.Now()
	return func() (Result, error) {
		*calls = append(*calls, time.Since(start))
		return Result{}, &url.Error{Op: "Post", URL: "x", Err: io.EOF}
	}
}

func TestSendChangeGivesUpAfterThreeSends(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls []time.Duration
		_, err := SendChange(t.Context(), "r1", lostSend(&calls))
		if want := []time.Duration{0, time.Second, 3 * time.Second}; !slices.Equal(calls, want) {
			t.Fatalf("sends at %v, want %v", calls, want)
		}
		var lost *LostAnswerError
		if !errors.As(err, &lost) || lost.RequestID != "r1" {
			t.Fatalf("error %#v, want a LostAnswerError for r1", err)
		}
		if !errors.Is(err, io.EOF) {
			t.Fatalf("error %v does not wrap the transport error", err)
		}
	})
}

func TestSendChangeStopsAtAnAnswer(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result Result
		err    error
	}{
		{"refusal", Result{Status: http.StatusConflict, Data: []byte(`{"code":"conflict"}`)}, nil},
		{"invalid response", Result{}, ErrInvalidResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				calls := 0
				r, err := SendChange(t.Context(), "r1", func() (Result, error) {
					calls++
					return tc.result, tc.err
				})
				if calls != 1 || !reflect.DeepEqual(r, tc.result) || err != tc.err {
					t.Fatalf("%d calls, result %+v, error %v; want 1 call and %+v, %v", calls, r, err, tc.result, tc.err)
				}
			})
		})
	}
}

func TestSendChangeWithoutRequestIDSendsOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls []time.Duration
		_, err := SendChange(t.Context(), "", lostSend(&calls))
		var transport *url.Error
		if len(calls) != 1 || !errors.As(err, &transport) || errors.As(err, new(*LostAnswerError)) {
			t.Fatalf("%d calls, error %#v; want 1 call and the raw transport error", len(calls), err)
		}
	})
}

// Ctrl-C during a send stops the resends at once. During the last send it is still an interruption, not a lost answer, so the
// caller prints no request id hint.
func TestSendChangeStopsWhenContextEnds(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cancel int
		want   []time.Duration
	}{
		{"first send", 1, []time.Duration{0}},
		{"last send", ChangeSends, []time.Duration{0, time.Second, 3 * time.Second}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var calls []time.Duration
				send := lostSend(&calls)
				_, err := SendChange(ctx, "r1", func() (Result, error) {
					if len(calls)+1 == tc.cancel {
						cancel()
					}
					return send()
				})
				if !slices.Equal(calls, tc.want) || errors.As(err, new(*LostAnswerError)) || !errors.Is(err, io.EOF) {
					t.Fatalf("sends at %v, error %#v; want sends at %v and the raw transport error", calls, err, tc.want)
				}
			})
		})
	}
}

// Ctrl-C while waiting to resend stops at once, without the rest of the wait or another send.
func TestSendChangeStopsWhenCancelledDuringBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var calls []time.Duration
		send := lostSend(&calls)
		done := make(chan error, 1)
		go func() {
			_, err := SendChange(ctx, "r1", send)
			done <- err
		}()
		synctest.Wait()
		cancel()
		synctest.Wait()
		var err error
		select {
		case err = <-done:
		default:
			t.Fatal("SendChange still waiting after cancel")
		}
		if !slices.Equal(calls, []time.Duration{0}) || time.Since(start) != 0 {
			t.Fatalf("sends at %v, returned after %v; want one send and no wait", calls, time.Since(start))
		}
		if errors.As(err, new(*LostAnswerError)) || !errors.Is(err, io.EOF) {
			t.Fatalf("error %#v, want the raw transport error", err)
		}
	})
}

func dialFailure(cause error) error {
	return &url.Error{Op: "Post", URL: "x", Err: &net.OpError{Op: "dial", Net: "tcp", Err: cause}}
}

// A send that could not connect never reached the agent, so nothing was admitted: there is nothing to resend or to follow.
func TestSendChangeDoesNotResendWhenNothingWasSent(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"refused", dialFailure(syscall.ECONNREFUSED)},
		{"name not found", dialFailure(&net.DNSError{Err: "no such host", Name: "agent.invalid", IsNotFound: true})},
		{"dial timeout", dialFailure(os.ErrDeadlineExceeded)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				calls := 0
				_, err := SendChange(t.Context(), "r1", func() (Result, error) {
					calls++
					return Result{}, tc.err
				})
				if calls != 1 || err != tc.err {
					t.Fatalf("%d calls, error %#v; want 1 call and the raw dial error", calls, err)
				}
			})
		})
	}
}

// Only a failure that may have come after the request reached the agent is resent: the connection closed or reset while the
// request was written or its answer awaited, or the answer timed out. Anything else failed before the request left.
func TestSendChangeResendsOnlyAfterAFailureThatMayHaveReachedTheAgent(t *testing.T) {
	post := func(err error) error { return &url.Error{Op: "Post", URL: "x", Err: err} }
	for _, tc := range []struct {
		name    string
		err     error
		resends bool
	}{
		{"closed", post(io.EOF), true},
		{"closed inside the answer", post(io.ErrUnexpectedEOF), true},
		{"reset", post(&net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ECONNRESET)}), true},
		{"broken pipe", post(&net.OpError{Op: "write", Net: "tcp", Err: os.NewSyscallError("write", syscall.EPIPE)}), true},
		{"reset on Windows", post(&net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("wsarecv", syscall.Errno(10054))}), true},
		{"aborted on Windows", post(&net.OpError{Op: "write", Net: "tcp", Err: os.NewSyscallError("wsasend", syscall.Errno(10053))}), true},
		{"read timeout", post(&net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}), true},
		{"refused", dialFailure(syscall.ECONNREFUSED), false},
		{"dial timeout", dialFailure(os.ErrDeadlineExceeded), false},
		{"invalid header", post(errors.New(`net/http: invalid header field value for "Authorization"`)), false},
		{"unsupported scheme", post(errors.New(`unsupported protocol scheme "ftp"`)), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				calls := 0
				_, err := SendChange(t.Context(), "r1", func() (Result, error) {
					calls++
					return Result{}, tc.err
				})
				lost := errors.As(err, new(*LostAnswerError))
				if tc.resends && (calls != ChangeSends || !lost) || !tc.resends && (calls != 1 || err != tc.err) {
					t.Fatalf("%d calls, error %#v; want resends=%t", calls, err, tc.resends)
				}
			})
		})
	}
}

// A header value the transport refuses fails before any connection is made: the agent saw nothing, so the request is not
// resent and is not a lost answer.
func TestSendChangeDoesNotResendARequestTheTransportRefused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		client := NewHTTPClient()
		dials := 0
		client.Transport.(*http.Transport).DialContext = func(context.Context, string, string) (net.Conn, error) {
			dials++
			return nil, errors.New("unexpected dial")
		}
		base := &url.URL{Scheme: "http", Host: "agent.invalid"}
		calls := 0
		_, err := SendChange(t.Context(), "r1", func() (Result, error) {
			calls++
			return DoResult(t.Context(), client, base, "/v1/", "tok\n", "POST", "restart", "", []byte(`{"request_id":"r1"}`))
		})
		if err == nil || calls != 1 || dials != 0 || time.Since(start) != 0 || errors.As(err, new(*LostAnswerError)) {
			t.Fatalf("%d sends, %d dials, %v elapsed, error %#v; want one send, no dial, no wait and the transport's error", calls, dials, time.Since(start), err)
		}
	})
}

// Once a send may have reached the agent, a later send that cannot connect does not undo that: the change may have been
// admitted, so the resends go on and a final loss is still a LostAnswerError.
func TestSendChangeKeepsResendingAfterALostAnswerEvenIfALaterDialFails(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first error
	}{
		{"closed after the request", &url.Error{Op: "Post", URL: "x", Err: io.EOF}},
		{"reset after the request", &url.Error{Op: "Post", URL: "x", Err: &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				refused := dialFailure(syscall.ECONNREFUSED)
				var calls []time.Duration
				_, err := SendChange(t.Context(), "r1", func() (Result, error) {
					calls = append(calls, time.Since(start))
					if len(calls) == 1 {
						return Result{}, tc.first
					}
					return Result{}, refused
				})
				if want := []time.Duration{0, time.Second, 3 * time.Second}; !slices.Equal(calls, want) {
					t.Fatalf("sends at %v, want %v", calls, want)
				}
				var lost *LostAnswerError
				if !errors.As(err, &lost) || lost.RequestID != "r1" || lost.Err != refused {
					t.Fatalf("error %#v, want a LostAnswerError for r1 wrapping the last dial error", err)
				}
			})
		})
	}
}
