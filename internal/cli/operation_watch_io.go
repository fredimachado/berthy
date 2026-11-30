package cli

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"time"

	"berthy/internal/agentclient"
	"berthy/internal/api"
)

type watchReader struct {
	client *http.Client
	target *agentclient.Target
	id     string
}

type watchOutput = api.OperationOutput

func (r watchReader) stream(ctx context.Context, after uint64, progress bool, accept func(agentclient.OperationEvent)) (uint64, agentclient.Result, error) {
	streamCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	opts := agentclient.OperationEventOptions{After: after, Progress: progress}
	return agentclient.ReadOperationEvents(streamCtx, r.client, r.target, r.id, opts, func(ev agentclient.OperationEvent) error {
		accept(ev)
		return nil
	})
}

func (r watchReader) output(ctx context.Context, state string) (*watchOutput, error) {
	outputURL := *r.target.Base
	outputURL.Path, outputURL.RawPath, outputURL.RawQuery = r.target.Prefix+"operations/"+url.PathEscape(r.id)+"/output", "", ""
	resp, err := agentclient.Send(ctx, r.client, http.MethodGet, outputURL.String(), r.target.Token, nil)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	resp.Body.Close() //nolint:errcheck // The read error and HTTP status determine whether the output is usable.
	if resp.StatusCode == http.StatusNotFound && state == "failed" {
		return nil, nil
	}
	var result watchOutput
	if err != nil || len(data) > 1<<20 || resp.StatusCode != http.StatusOK || json.Unmarshal(data, &result) != nil {
		return nil, agentclient.ErrInvalidResponse
	}
	return &result, nil
}
