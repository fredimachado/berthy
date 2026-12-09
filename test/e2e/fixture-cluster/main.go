// fixture-cluster inspects delivery checkpoints, seeds credentials and reads registered server tokens in disposable e2e
// state.
package main

import (
	"context"
	"database/sql"
	"encoding/base64"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"

	"kedgr/internal/agent"
	"kedgr/internal/api"
	"kedgr/internal/state"
)

func run(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("expected notified, secret or server-token")
	}
	switch args[0] {
	case "notified":
		if len(args) != 4 {
			return fmt.Errorf("expected notified STATE_DB CHECK STATE")
		}
		u := url.URL{Scheme: "file", Path: args[1], RawQuery: "mode=ro"}
		db, err := sql.Open("sqlite", u.String())
		if err != nil {
			return err
		}
		defer db.Close()
		var got string
		err = db.QueryRow("SELECT notified_state FROM checks WHERE environment=? AND name=?", agent.ClusterEnvironment, args[2]).Scan(&got)
		if err != nil {
			return err
		}
		if got != args[3] {
			return fmt.Errorf("check %s has notified state %q, want %q", args[2], got, args[3])
		}
		return nil
	case "secret":
		if len(args) != 3 {
			return fmt.Errorf("expected secret CONFIG NAME")
		}
		f, err := agent.LoadFile(args[1])
		if err != nil {
			return err
		}
		value, err := io.ReadAll(io.LimitReader(os.Stdin, api.MaxSecretValue+1))
		if err != nil || len(value) == 0 || len(value) > api.MaxSecretValue {
			return fmt.Errorf("invalid fixture credential input")
		}
		defer clear(value)
		return agent.WriteClusterSecret(context.Background(), f.Cluster, args[2], value)
	case "server-token":
		// The node token of a registered server, as the agent sends it: unpadded base64url. The agent must be stopped,
		// because the store has one owner.
		if len(args) != 4 {
			return fmt.Errorf("expected server-token STATE_DB NODE_ID KEY_FILE")
		}
		// The store opens its state directory's state.db, so any other file name would read a different file.
		if filepath.Base(args[1]) != "state.db" {
			return fmt.Errorf("STATE_DB must be a state directory's state.db")
		}
		s, err := state.Open(filepath.Dir(args[1]), args[3], agent.ClusterEnvironment)
		if err != nil {
			return err
		}
		defer s.Close() //nolint:errcheck // The token read and the write to stdout determine the result.
		token, err := s.ServerToken(context.Background(), args[2])
		if err != nil {
			return err
		}
		defer clear(token)
		_, err = fmt.Println(base64.RawURLEncoding.EncodeToString(token))
		return err
	default:
		return fmt.Errorf("unknown fixture command")
	}
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
