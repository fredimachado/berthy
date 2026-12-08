package agent

import (
	"context"
	"errors"
	"net"
	"sync"
)

// errTransfersClosed refuses a transfer once the runtime began to shut down.
var errTransfersClosed = errors.New("the agent is stopping")

// transferSet is the move's transfers in flight. Each owns a connection its handler took over and the goroutines that serve
// it, and writes the store when it ends. http.Server.Shutdown does not track a connection a handler took over, so the
// runtime's shutdown closes every transfer and joins it before its store closes [C39-11].
type transferSet struct {
	mu     sync.Mutex
	closed bool
	live   map[*transfer]struct{}
	wg     sync.WaitGroup
}

// transfer is one transfer in flight. Its context ends when the transfer set closes it. conn is nil until attach.
type transfer struct {
	set    *transferSet
	conn   net.Conn
	ctx    context.Context
	cancel context.CancelFunc
}

func newTransferSet() *transferSet {
	return &transferSet{live: map[*transfer]struct{}{}}
}

// reserve takes a transfer into the set before its handler changes anything, or refuses it once closeAll ran. From here
// shutdown waits for it, so whatever the handler claims it can forget in an open store, also when it is refused later. The
// caller calls done when the transfer and every goroutine it started have ended.
func (s *transferSet) reserve() (*transfer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errTransfersClosed
	}
	ctx, cancel := context.WithCancel(context.Background())
	t := &transfer{set: s, ctx: ctx, cancel: cancel}
	s.live[t] = struct{}{}
	s.wg.Add(1)
	return t, nil
}

// attach gives the transfer the connection its handler took over, or refuses it once closeAll ran: the handler then still
// owns conn and cleans up before done.
func (t *transfer) attach(conn net.Conn) error {
	t.set.mu.Lock()
	defer t.set.mu.Unlock()
	if t.set.closed {
		return errTransfersClosed
	}
	t.conn = conn
	return nil
}

// done ends the transfer: its context, its connection, and its place in the set.
func (t *transfer) done() {
	t.set.mu.Lock()
	delete(t.set.live, t)
	conn := t.conn
	t.set.mu.Unlock()
	t.cancel()
	if conn != nil {
		_ = conn.Close() //nolint:errcheck // The transfer has ended; a connection already closed by the peer or closeAll is fine.
	}
	t.set.wg.Done()
}

// stopping reports whether the set began to shut down, so a transfer that failed can tell the client why.
func (s *transferSet) stopping() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// closeAll refuses every later transfer and ends every transfer in flight: its context, and its connection, which unblocks
// the goroutines that read or write it.
func (s *transferSet) closeAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	for t := range s.live {
		t.cancel()
		if t.conn != nil {
			_ = t.conn.Close() //nolint:errcheck // Closing is how shutdown ends the transfer; its own end reports the outcome.
		}
	}
}

// wait returns once every transfer the set took has ended.
func (s *transferSet) wait() { s.wg.Wait() }
