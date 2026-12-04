package cli

import (
	"errors"
	"net"
	"os"
	"syscall"
	"testing"
)

func TestListenFailure(t *testing.T) {
	const addr = "192.0.2.1:7710"
	for _, tt := range []struct {
		name string
		err  error
		want string
	}{
		{"address unavailable", syscall.EADDRNOTAVAIL, `cannot listen on 192.0.2.1:7710: this server does not have that address; if its address changed, give it back (see "The server's address changed" in the user guide)`},
		{"address in use", syscall.EADDRINUSE, "cannot listen on 192.0.2.1:7710: another process is using it"},
		{"other bind failure", errors.New("private bind diagnostic"), "cannot listen on 192.0.2.1:7710"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := &net.OpError{Op: "listen", Net: "tcp", Err: os.NewSyscallError("bind", tt.err)}
			if got := listenFailure(addr, err); got != tt.want {
				t.Errorf("listenFailure = %q, want %q", got, tt.want)
			}
		})
	}
}
