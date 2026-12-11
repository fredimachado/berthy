package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"kedgr/internal/engine"
	"kedgr/internal/logctx"
)

// ownNodeTimeout bounds the reads and updates that label the agent's node at start.
const ownNodeTimeout = 30 * time.Second

// LabelOwnNode makes the agent's node carry kedgr.server=name, the label an OnServer placement constraint matches. The
// agent owns the label: an absent one is added, and a differing one is replaced and logged, so a later agent.json server
// takes effect at the next start. A version conflict is retried once. A failure is logged and the agent keeps running;
// the deploy's placement check then refuses a placement on this server.
func LabelOwnNode(ctx context.Context, cluster engine.Cluster, name string) {
	log := logctx.From(ctx, nil)
	ctx, cancel := context.WithTimeout(ctx, ownNodeTimeout)
	defer cancel()
	err := labelOwnNode(ctx, cluster, name)
	if errors.Is(err, engine.ErrNodeVersionConflict) {
		err = labelOwnNode(ctx, cluster, name)
	}
	if err != nil {
		// Docker's error can carry data, so the journal gets a fixed text.
		log.WarnContext(ctx, "cannot label the agent's server", "server", name)
	}
}

// labelOwnNode reads the agent's node and, unless its kedgr.server label is name already, updates it at the version read.
func labelOwnNode(ctx context.Context, cluster engine.Cluster, name string) error {
	node, err := cluster.OwnNode(ctx)
	if err != nil {
		return err
	}
	var spec map[string]json.RawMessage
	if err := json.Unmarshal(node.Spec, &spec); err != nil {
		return err
	}
	labels := map[string]string{}
	if raw, ok := spec["Labels"]; ok && !bytes.Equal(raw, []byte("null")) {
		if err := json.Unmarshal(raw, &labels); err != nil {
			return err
		}
	}
	old, had := labels["kedgr.server"]
	if had && old == name {
		return nil
	}
	labels["kedgr.server"] = name
	if spec["Labels"], err = json.Marshal(labels); err != nil {
		return err
	}
	body, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	if err := cluster.UpdateNode(ctx, node.ID, node.Version, body); err != nil {
		return err
	}
	if had {
		logctx.From(ctx, nil).InfoContext(ctx, "agent server label corrected", "server", name)
	}
	return nil
}
