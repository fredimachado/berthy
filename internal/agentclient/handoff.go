package agentclient

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"net/url"

	"kedgr/internal/api"
)

// OpenHandoffImport asks the target agent of t to fill the recorded volume from an archive the caller streams over the session
// protocol, and returns the connection once the agent switches protocols, with the reader that holds whatever followed the
// answer. attempt is the caller's verified attempt of the move, the one the target answered; the request carries nothing
// else. The connection closes when ctx ends. A refusal is returned as an error carrying Message(status, body).
func OpenHandoffImport(ctx context.Context, t *Target, volume, attempt string) (net.Conn, *bufio.Reader, error) {
	body, err := json.Marshal(api.HandoffImportStart{Attempt: attempt})
	if err != nil {
		return nil, nil, err
	}
	return openUpgrade(ctx, t, "handoff/volumes/"+url.PathEscape(volume)+"/import", body, true)
}
