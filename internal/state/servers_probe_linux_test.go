//go:build linux

package state

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// killedWriterEnv names the state directory a child of TestReadRegisteredServersAfterAKill writes to before it is killed.
const killedWriterEnv = "KEDGR_TEST_KILLED_WRITER_DIR"

// killedToken is the node token the killed writer registers.
var killedToken = bytes.Repeat([]byte{0x5c}, 32)

// writeAndWait is the killed writer: it claims the cluster store in dir, stops checkpoints, registers checkNodeID, says
// "ready" and waits to be killed, so the registration is committed only in the WAL.
func writeAndWait(dir string) error {
	ctx := context.Background()
	s, err := Open(dir, filepath.Join(dir, "key"), ClusterEnvironment)
	if err != nil {
		return err
	}
	if err := s.Claim(ctx, ClusterProject); err != nil {
		return err
	}
	if _, err := s.db.Exec("PRAGMA wal_checkpoint(TRUNCATE); PRAGMA wal_autocheckpoint=0"); err != nil {
		return err
	}
	if err := s.PutServer(ctx, checkNodeID, netip.MustParseAddrPort("10.0.0.5:7711"), killedToken); err != nil {
		return err
	}
	fmt.Println("ready")
	select {}
}

// An agent killed while it ran leaves its cluster store with a WAL that holds committed frames no checkpoint wrote back,
// and its shared memory, or, once something removed it, the WAL alone. The next agent's ReadServers reads that store
// before it opens it, and must see the committed servers row without writing to the store, so the agent starts again
// after a crash. The database file alone, without its WAL, has no row: the registration really is only in the WAL.
func TestReadRegisteredServersAfterAKill(t *testing.T) {
	if dir := os.Getenv(killedWriterEnv); dir != "" {
		if err := writeAndWait(dir); err != nil {
			fmt.Println(err)
			os.Exit(1)
		}
	}
	ctx := context.Background()
	// A private copy the read may take goes under TMPDIR; it must be gone afterwards.
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	dir := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(dir, "key")
	if err := os.WriteFile(keyFile, make([]byte, 32), 0600); err != nil {
		t.Fatal(err)
	}
	if err := CopyTestDatabase(dir); err != nil {
		t.Fatal(err)
	}
	child := exec.Command(os.Args[0], "-test.run=^TestReadRegisteredServersAfterAKill$")
	child.Env = append(os.Environ(), killedWriterEnv+"="+dir)
	out, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	line := make(chan string, 1)
	go func() {
		s, _ := bufio.NewReader(out).ReadString('\n') //nolint:errcheck // An empty line fails the check below.
		line <- s
	}()
	select {
	case got := <-line:
		if got != "ready\n" {
			child.Process.Kill() //nolint:errcheck // The writer's failure determines the result.
			child.Wait()         //nolint:errcheck // The writer's failure determines the result.
			t.Fatalf("the writer said %q", got)
		}
	case <-time.After(time.Minute): // failure-only watchdog
		child.Process.Kill() //nolint:errcheck // The missing answer determines the result.
		child.Wait()         //nolint:errcheck // The missing answer determines the result.
		t.Fatal("the writer did not answer within a minute")
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	child.Wait() //nolint:errcheck // A killed process exits with an error.
	for _, sidecar := range []string{"state.db-wal", "state.db-shm"} {
		if info, err := os.Stat(filepath.Join(dir, sidecar)); err != nil || info.Size() == 0 {
			t.Fatalf("the kill left no %s: %v", sidecar, err)
		}
	}
	key, err := ReadSettledKey(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		image string
		want  int
	}{
		{"wal and shm, as the kill left them", dir, 1},
		{"wal without shm", copyFiles(t, dir, "state.db", "state.db-wal"), 1},
		{"the database file alone", copyFiles(t, dir, "state.db"), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := dirContents(t, tc.image)
			servers, err := ReadRegisteredServers(ctx, tc.image, key)
			if err != nil {
				t.Fatal(err)
			}
			if len(servers) != tc.want || tc.want == 1 && (servers[0].NodeID != checkNodeID || !bytes.Equal(servers[0].Token, killedToken)) {
				t.Fatalf("servers %+v, want %d registration of %s", servers, tc.want, checkNodeID)
			}
			if after := dirContents(t, tc.image); !maps.Equal(before, after) {
				t.Fatalf("the read changed %v", changedFiles(before, after))
			}
			if left, err := os.ReadDir(tmp); err != nil || len(left) != 0 {
				t.Fatalf("the read left %v in TMPDIR (%v)", left, err)
			}
		})
	}
}
