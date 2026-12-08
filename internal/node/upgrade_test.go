package node

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"kedgr/internal/nodeproto"
)

// watchdog bounds a wait that only a regression makes long. Success is the event itself.
const watchdog = time.Minute

// TestNodeBridgesAnUpgradedStream attaches through a real node server to a fake Docker that upgrades to a raw stream. Bytes
// flow both ways; the client's half-close reaches Docker as EOF while Docker can still write back; and once the client
// closes, Docker's connection ends.
func TestNodeBridgesAnUpgradedStream(t *testing.T) {
	d := scopedDocker(t)
	sawEOF := make(chan []byte, 1) // what Docker read before the client's half-close reached it
	ended := make(chan error, 1)   // Docker's write error once the node closed its connection
	var (
		mu         sync.Mutex
		dockerConn net.Conn
		attaches   sync.WaitGroup
	)
	d.setAttach(func(w http.ResponseWriter, r *http.Request) {
		attaches.Add(1)
		defer attaches.Done()
		conn, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			ended <- err
			return
		}
		mu.Lock()
		dockerConn = conn
		mu.Unlock()
		defer conn.Close() //nolint:errcheck // the test reads the stream's events, not the close
		_, _ = brw.WriteString("HTTP/1.1 101 UPGRADED\r\nContent-Type: application/vnd.docker.raw-stream\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\nfrom docker")
		if err := brw.Flush(); err != nil {
			ended <- err
			return
		}
		in, _ := io.ReadAll(brw) // ends at the client's half-close; the test compares what arrived
		sawEOF <- in
		if _, err := conn.Write([]byte("after eof")); err != nil {
			ended <- err
			return
		}
		// Write until the node closes the connection, which it does once the client has closed its own.
		for {
			if _, err := conn.Write([]byte("x")); err != nil {
				ended <- err
				return
			}
		}
	})
	var served sync.WaitGroup
	h := newTestHandler(t, d.dial, fakeHost{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served.Add(1)
		defer served.Done()
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	client, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Release whatever a failure left open, then join the node's handler and Docker's.
		client.Close() //nolint:errcheck // teardown: the stream's result is already asserted
		mu.Lock()
		if dockerConn != nil {
			dockerConn.Close() //nolint:errcheck // teardown: the stream's result is already asserted
		}
		mu.Unlock()
		attaches.Wait()
		served.Wait()
	})
	if err := client.SetDeadline(time.Now().Add(watchdog)); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(client, "POST /v1.44/containers/web.1.abc/attach?stream=1&stdin=1&stdout=1 HTTP/1.1\r\nHost: node\r\nAuthorization: %s\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n", bearer(testToken)); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(client)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("attach: %v %v", resp, err)
	}
	readExactly(t, br, "from docker")
	if _, err := client.Write([]byte("to docker")); err != nil {
		t.Fatal(err)
	}
	if err := client.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	select {
	case in := <-sawEOF:
		if string(in) != "to docker" {
			t.Fatalf("Docker read %q", in)
		}
	case err := <-ended:
		t.Fatalf("Docker's stream ended before EOF: %v", err)
	case <-time.After(watchdog):
		t.Fatal("Docker never saw the client's half-close")
	}
	readExactly(t, br, "after eof")
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ended:
	case <-time.After(watchdog):
		t.Fatal("Docker's connection did not end after the client closed")
	}
	got := d.requests()
	if len(got) != 2 || got[1].URI != "/v1.44/containers/"+idWeb+"/attach?stream=1&stdin=1&stdout=1" {
		t.Fatalf("Docker received %+v", got)
	}
}

// TestNodeRefusesAnUpgradeToAnotherProtocol refuses, before any request reaches Docker, an attach that asks to switch to
// anything but tcp, the one protocol Docker's attach answers. tcp in any case is forwarded.
func TestNodeRefusesAnUpgradeToAnotherProtocol(t *testing.T) {
	d := scopedDocker(t)
	h := newTestHandler(t, d.dial, fakeHost{})
	const attach = "/v1.44/containers/web.1.abc/attach?stream=1&stdin=1&stdout=1"
	for name, upgrade := range map[string][]string{
		"h2c":                 {"h2c"},
		"websocket":           {"websocket"},
		"tcp among others":    {"tcp, h2c"},
		"two Upgrade headers": {"tcp", "tcp"},
		"an empty Upgrade":    {""},
		"no Upgrade header":   nil,
	} {
		d.reset()
		header := authorized()
		header.Set("Connection", "Upgrade")
		header["Upgrade"] = upgrade
		w := serve(h, http.MethodPost, attach, header)
		if w.Code != http.StatusForbidden || fault(t, w) != nodeproto.FaultRoute || len(d.requests()) != 0 {
			t.Errorf("%s: %d %s, Docker received %+v", name, w.Code, w.Body, d.requests())
		}
	}
	d.reset()
	header := authorized()
	header.Set("Connection", "Upgrade")
	header.Set("Upgrade", "TCP")
	if w := serve(h, http.MethodPost, attach, header); w.Code != http.StatusOK || len(d.requests()) != 2 {
		t.Fatalf("TCP: %d %s, Docker received %+v", w.Code, w.Body, d.requests())
	}
}

// TestNodeClosesAMismatchedUpgrade has Docker answer the node's tcp upgrade with a 101 that is not exactly one switch to
// tcp. The node answers 502 and closes its connection to Docker rather than leave it open.
func TestNodeClosesAMismatchedUpgrade(t *testing.T) {
	d := scopedDocker(t)
	var (
		mu          sync.Mutex
		dockerConns []net.Conn
		attaches    sync.WaitGroup
	)
	t.Cleanup(func() {
		// Release the connections a regression leaves open, then join Docker's handlers.
		mu.Lock()
		for _, conn := range dockerConns {
			conn.Close() //nolint:errcheck // teardown: the close events are already asserted
		}
		mu.Unlock()
		attaches.Wait()
	})
	h := newTestHandler(t, d.dial, fakeHost{})
	for name, fields := range map[string]string{
		"h2c":                    "Connection: Upgrade\r\nUpgrade: h2c\r\n",
		"tcp, then h2c":          "Connection: Upgrade\r\nUpgrade: tcp\r\nUpgrade: h2c\r\n",
		"tcp twice":              "Connection: Upgrade\r\nUpgrade: tcp\r\nUpgrade: tcp\r\n",
		"tcp without Connection": "Upgrade: tcp\r\n",
		"tcp, h2c in one field":  "Connection: Upgrade\r\nUpgrade: tcp, h2c\r\n",
	} {
		closed := make(chan struct{}, 1) // Docker's read ended: the node closed the connection
		d.setAttach(func(w http.ResponseWriter, _ *http.Request) {
			attaches.Add(1)
			defer attaches.Done()
			conn, brw, err := http.NewResponseController(w).Hijack()
			if err != nil {
				return
			}
			mu.Lock()
			dockerConns = append(dockerConns, conn)
			mu.Unlock()
			defer conn.Close() //nolint:errcheck // the test reads the close event, not the close's result
			_, _ = brw.WriteString("HTTP/1.1 101 UPGRADED\r\n" + fields + "\r\n")
			if brw.Flush() != nil {
				return
			}
			_, _ = io.Copy(io.Discard, brw) // ends when the node closes the connection
			select {
			case closed <- struct{}{}:
			default:
			}
		})
		header := authorized()
		header.Set("Connection", "Upgrade")
		header.Set("Upgrade", "tcp")
		if w := serve(h, http.MethodPost, "/v1.44/containers/web.1.abc/attach?stream=1&stdin=1&stdout=1", header); w.Code != http.StatusBadGateway {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
		select {
		case <-closed:
		case <-time.After(watchdog):
			t.Fatalf("%s: the node left Docker's connection open", name)
		}
	}
}

// readExactly reads len(want) bytes from r and checks them.
func readExactly(t *testing.T, r io.Reader, want string) {
	t.Helper()
	got := make([]byte, len(want))
	if _, err := io.ReadFull(r, got); err != nil || string(got) != want {
		t.Fatalf("read %q, %v; want %q", got, err, want)
	}
}
