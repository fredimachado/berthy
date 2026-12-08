package agent

import (
	"errors"
	"net"
	"testing"
)

// The transfer set ends every transfer in flight when shutdown closes it, by its context and its connection, and refuses
// every later one, and a connection attached late; wait returns once each transfer it took is done.
func TestTransferSetClosesAndRefuses(t *testing.T) {
	set := newTransferSet()
	agentEnd, peer := net.Pipe()
	defer peer.Close()
	tr, err := set.reserve()
	if err == nil {
		err = tr.attach(agentEnd)
	}
	if err != nil {
		t.Fatal(err)
	}
	// A transfer reserved before the shutdown and attached after it is refused, and still waited for.
	late, err := set.reserve()
	if err != nil {
		t.Fatal(err)
	}
	if set.stopping() {
		t.Fatal("a fresh set reports it is stopping")
	}
	set.closeAll()
	if tr.ctx.Err() == nil {
		t.Fatal("closeAll left the transfer's context running")
	}
	if _, err = peer.Read(make([]byte, 1)); err == nil {
		t.Fatal("closeAll left the transfer's connection open")
	}
	other, otherPeer := net.Pipe()
	defer other.Close()
	defer otherPeer.Close()
	if _, err = set.reserve(); !errors.Is(err, errTransfersClosed) || !set.stopping() {
		t.Fatalf("reserve after closeAll = %v, want it refused", err)
	}
	if err = late.attach(other); !errors.Is(err, errTransfersClosed) || late.ctx.Err() == nil {
		t.Fatalf("attach after closeAll = %v, want it refused with its context ended", err)
	}
	late.done()
	tr.done()
	set.wait()
}
