package agent

import (
	"errors"
	"net"
	"testing"
)

// The transfer set ends every transfer in flight when shutdown closes it, by its context and its connection, and refuses
// every later one; wait returns once each transfer it took is done.
func TestTransferSetClosesAndRefuses(t *testing.T) {
	set := newTransferSet()
	agentEnd, peer := net.Pipe()
	defer peer.Close()
	tr, err := set.add(agentEnd)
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
	if _, err = set.add(other); !errors.Is(err, errTransfersClosed) || !set.stopping() {
		t.Fatalf("add after closeAll = %v, want it refused", err)
	}
	tr.done()
	set.wait()
}
