package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"kedgr/internal/nodeproto"
	"kedgr/internal/setup"
	"kedgr/internal/swarmjoin"
	"kedgr/internal/swarmjoin/swarmjointest"
)

func TestSwarmJoinHelpersRefuseUsageFirst(t *testing.T) {
	previous := newSwarmJoinHelper
	t.Cleanup(func() { newSwarmJoinHelper = previous })
	opened := 0
	newSwarmJoinHelper = func(string, io.Writer) (swarmJoinHelper, bool) {
		opened++
		return swarmJoinHelper{}, false
	}
	for _, tc := range []struct {
		name, usage string
		valid       []string
		bad         [][]string
	}{
		{"join-key", "usage: kedgr agent join-key\n", nil, [][]string{{"extra"}}},
		{"join-token", "usage: kedgr agent join-token <worker|manager>\n", []string{"worker"}, [][]string{nil, {"worker", "extra"}, {"bogus"}}},
		{"swarm-join", "usage: kedgr agent swarm-join ADVERTISE MANAGER_ADDRESS\n", []string{"10.0.0.2", "10.0.0.1"}, [][]string{nil, {"10.0.0.2"}, {"10.0.0.2", "10.0.0.1", "extra"}, {"--", "10.0.0.1"}, {"10.0.0.2", "--"}, {"bad", "10.0.0.1"}, {"10.0.0.2", "0.0.0.0"}}},
		{"join-token-rotate", "usage: kedgr agent join-token-rotate <worker|manager>\n", []string{"manager"}, [][]string{nil, {"manager", "extra"}, {"bogus"}}},
		{"swarm-leave", "usage: kedgr agent swarm-leave\n", nil, [][]string{{"extra"}}},
		{"node-label", "usage: kedgr agent node-label\n", nil, [][]string{{"extra"}}},
		{"reach", "usage: kedgr agent reach ADDRESS:PORT\n", []string{"10.0.0.1:2377"}, [][]string{nil, {"10.0.0.1"}, {"10.0.0.1:0"}, {"0.0.0.0:2377"}, {"bad:2377"}, {"10.0.0.1:2377", "extra"}}},
		{"host-mtu", "usage: kedgr agent host-mtu ADDRESS\n", []string{"10.0.0.1"}, [][]string{nil, {"bad"}, {"0.0.0.0"}, {"10.0.0.1:2377"}, {"10.0.0.1", "extra"}}},
		{"node-protocol", "usage: kedgr agent node-protocol\n", nil, [][]string{{"extra"}}},
	} {
		bad := append(tc.bad, append(append([]string{}, tc.valid...), "--", "extra"), []string{"--"}, []string{"--help"})
		for _, args := range bad {
			var out, diag bytes.Buffer
			code := Run(append([]string{"agent", tc.name}, args...), &out, &diag)
			if code != 2 || out.Len() != 0 || diag.String() != tc.usage || opened != 0 {
				t.Errorf("%s %q: exit %d, stdout %q, stderr %q, opened %d", tc.name, args, code, out.String(), diag.String(), opened)
			}
		}
	}
}

func joinHelperCall(t *testing.T, name string, args []string, input []byte) (int, []byte, []byte) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, err := w.Write(input); err != nil {
		w.Close()
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	previous := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = previous }()
	var out, diag bytes.Buffer
	code := Run(append([]string{"agent", name}, args...), &out, &diag)
	return code, out.Bytes(), diag.Bytes()
}

func takeJoinCall(t *testing.T, calls <-chan swarmjointest.Call) swarmjointest.Call {
	t.Helper()
	select {
	case call := <-calls:
		return call
	case <-time.After(30 * time.Second):
		t.Fatal("helper did not reach Docker")
		return swarmjointest.Call{}
	}
}

func TestJoinHelpersNeverSendTheTokenInClear(t *testing.T) {
	previous := newSwarmJoinHelper
	t.Cleanup(func() { newSwarmJoinHelper = previous })
	for _, role := range []string{"worker", "manager"} {
		t.Run(role, func(t *testing.T) {
			calls := make(chan swarmjointest.Call, 16)
			client := swarmjoin.New(swarmjointest.Docker(t, calls))
			key := filepath.Join(t.TempDir(), "join.key")
			newSwarmJoinHelper = func(string, io.Writer) (swarmJoinHelper, bool) {
				return swarmJoinHelper{keyPath: key, docker: client}, true
			}
			var streams [][]byte
			assertNoToken := func() {
				t.Helper()
				for _, token := range []string{swarmjointest.WorkerToken, swarmjointest.ManagerToken} {
					forms := []string{token, base64.StdEncoding.EncodeToString([]byte(token)), base64.RawStdEncoding.EncodeToString([]byte(token)), base64.URLEncoding.EncodeToString([]byte(token)), base64.RawURLEncoding.EncodeToString([]byte(token)), hex.EncodeToString([]byte(token)), strings.ToUpper(hex.EncodeToString([]byte(token))), "SWMTKN-1-"}
					for _, stream := range streams {
						for _, form := range forms {
							if bytes.Contains(stream, []byte(form)) {
								t.Fatal("a recorded helper stream contains a token representation")
							}
						}
					}
				}
			}
			run := func(name string, args []string, input []byte, want int) []byte {
				t.Helper()
				code, out, diag := joinHelperCall(t, name, args, input)
				streams = append(streams, bytes.Clone(input), bytes.Clone(out), bytes.Clone(diag))
				assertNoToken()
				if code != want || (want == 0 && len(diag) != 0) {
					t.Fatalf("%s exit %d, want %d", name, code, want)
				}
				return out
			}
			public := run("join-key", nil, nil, 0)
			wrapped := run("join-token", []string{role}, append(bytes.Clone(public), []byte(setup.ClusterSecretEnd)...), 0)
			if call := takeJoinCall(t, calls); call.Method != "GET" || call.Path != "/swarm" {
				t.Fatal("join-token did not fetch the Swarm")
			}
			if out := run("swarm-join", []string{"10.0.0.2", "10.0.0.1"}, append(bytes.Clone(wrapped), []byte(setup.ClusterSecretEnd)...), 0); len(out) != 0 {
				t.Fatal("swarm-join printed an answer")
			}
			call := takeJoinCall(t, calls)
			var body struct{ JoinToken string }
			if err := json.Unmarshal(call.Body, &body); err != nil {
				t.Fatal(err)
			}
			want := swarmjointest.WorkerToken
			if role == "manager" {
				want = swarmjointest.ManagerToken
			}
			if call.Method != "POST" || call.Path != "/swarm/join" || body.JoinToken != want {
				t.Fatal("Docker did not receive the selected join token")
			}
			if _, err := os.Stat(key); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("joining left its private key behind")
			}
			if out := run("join-token-rotate", []string{role}, nil, 0); len(out) != 0 {
				t.Fatal("rotation printed an answer")
			}
			takeJoinCall(t, calls)
			if call := takeJoinCall(t, calls); call.Method != "POST" || !strings.HasPrefix(call.Path, "/swarm/update?version=7&rotate") {
				t.Fatal("rotation helper did not reach Docker")
			}
			if out := run("swarm-leave", nil, nil, 0); len(out) != 0 {
				t.Fatal("leave printed an answer")
			}
			if call := takeJoinCall(t, calls); call.Method != "POST" || call.Path != "/swarm/leave" {
				t.Fatal("leave helper forced a leave or used the wrong endpoint")
			}
			client = swarmjoin.New(func(context.Context) (net.Conn, error) {
				return nil, errors.New(swarmjointest.ManagerToken)
			})
			if out := run("swarm-leave", nil, nil, 1); len(out) != 0 {
				t.Fatal("failed leave printed an answer")
			}
			assertNoToken()
		})
	}
}

func TestAgentReachAndHostMTU(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if c, err := ln.Accept(); err == nil {
			_ = c.Close()
		}
	}()
	var out, diag bytes.Buffer
	code := Run([]string{"agent", "reach", addr}, &out, &diag)
	_ = ln.Close()
	<-done
	if code != 0 || out.Len() != 0 || diag.Len() != 0 {
		t.Fatalf("reach open listener: exit %d, out %q, err %q", code, out.String(), diag.String())
	}

	out.Reset()
	diag.Reset()
	code = Run([]string{"agent", "reach", addr}, &out, &diag)
	if code != 1 || out.Len() != 0 || diag.String() != "reach: not reachable\n" {
		t.Fatalf("reach closed listener: exit %d, out %q, err %q", code, out.String(), diag.String())
	}

	var haveAddr string
	var wantMTU int
	if ifaces, err := net.Interfaces(); err == nil {
		for _, iface := range ifaces {
			if iface.MTU <= 0 {
				continue
			}
			addrs, err := iface.Addrs()
			if err != nil {
				continue
			}
			for _, a := range addrs {
				if ipn, ok := a.(*net.IPNet); ok && ipn.IP != nil && !ipn.IP.IsUnspecified() && !ipn.IP.IsLinkLocalUnicast() {
					haveAddr = ipn.IP.String()
					wantMTU = iface.MTU
					break
				}
			}
			if haveAddr != "" {
				break
			}
		}
	}
	if haveAddr != "" {
		out.Reset()
		diag.Reset()
		code = Run([]string{"agent", "host-mtu", haveAddr}, &out, &diag)
		if code != 0 || diag.Len() != 0 {
			t.Fatalf("host-mtu %s: exit %d, out %q, err %q", haveAddr, code, out.String(), diag.String())
		}
		if mtu, err := strconv.Atoi(strings.TrimSpace(out.String())); err != nil || mtu != wantMTU {
			t.Fatalf("host-mtu %s stdout = %q (err %v), want %d", haveAddr, out.String(), err, wantMTU)
		}
	}

	out.Reset()
	diag.Reset()
	code = Run([]string{"agent", "host-mtu", "192.0.2.254"}, &out, &diag)
	if code != 1 || out.Len() != 0 || diag.String() != "host-mtu: could not read interface MTU\n" {
		t.Fatalf("host-mtu absent ip: exit %d, out %q, err %q", code, out.String(), diag.String())
	}

	out.Reset()
	diag.Reset()
	code = Run([]string{"agent", "node-protocol"}, &out, &diag)
	wantProto := strconv.Itoa(nodeproto.Protocol) + "\n"
	if code != 0 || out.String() != wantProto || diag.Len() != 0 {
		t.Fatalf("node-protocol: exit %d, out %q, err %q, want %q", code, out.String(), diag.String(), wantProto)
	}
}
