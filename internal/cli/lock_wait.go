package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"berthy/internal/agentclient"
	"berthy/internal/api"
)

func validLockWait(value string) bool {
	if value == "" {
		return true
	}
	duration, err := time.ParseDuration(value)
	return err == nil && duration > 0
}

var errLockWaitTerminal = errors.New("terminal event")

func waitForDeployLock(ctx context.Context, client *http.Client, target *agentclient.Target, u *url.URL, method string, payload []byte, f commandFlags, result agentclient.Result, errout io.Writer) (agentclient.Result, error) {
	duration, err := time.ParseDuration(f.lockWait)
	if err != nil || duration <= 0 {
		return result, fmt.Errorf("--lock-wait requires a positive duration")
	}
	waitCtx, cancel := context.WithTimeout(ctx, duration)
	defer cancel()
	deadline, _ := waitCtx.Deadline()
	holder := ""
	for result.Status == http.StatusConflict {
		status, err := askAgent(waitCtx, client, agentURL(target.Base, target.Prefix, "lock"), target.Token, http.MethodGet, nil)
		if err != nil {
			if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
				return result, fmt.Errorf("deploy lock still held by %s after %s", holder, f.lockWait)
			}
			return result, err
		}
		var lock api.LockStatus
		if status.Status != http.StatusOK || json.Unmarshal(status.Data, &lock) != nil {
			return result, errors.New("invalid lock status response")
		}
		if !lock.Locked {
			return result, nil
		}
		if lock.OperationID == nil || *lock.OperationID == "" {
			return result, nil
		}
		if lock.Holder != nil {
			holder = *lock.Holder
		}
		if !f.json {
			fmt.Fprintf(errout, "waiting for deploy lock held by %s (operation %s, %s left)\n", safeSecretText(holder, target.Token), safeSecretText(*lock.OperationID, target.Token), time.Until(deadline))
		}
		streamClient := *client
		streamClient.Timeout = 0
		var cursor uint64
		for {
			var stream agentclient.Result
			cursor, stream, err = agentclient.ReadOperationEvents(waitCtx, &streamClient, target, *lock.OperationID, agentclient.OperationEventOptions{After: cursor}, func(event agentclient.OperationEvent) error {
				if event.Kind == "terminal" {
					return errLockWaitTerminal
				}
				return nil
			})
			if errors.Is(err, errLockWaitTerminal) {
				break
			}
			if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
				return result, fmt.Errorf("deploy lock still held by %s after %s", holder, f.lockWait)
			}
			if err != nil {
				return result, err
			}
			if stream.Status != http.StatusOK {
				return result, errors.New(agentclient.Message(stream.Status, stream.Data))
			}
		}
		result, err = askAgent(waitCtx, client, u, target.Token, method, payload)
		if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
			return result, fmt.Errorf("deploy lock still held by %s after %s", holder, f.lockWait)
		}
		if err != nil {
			return result, err
		}
	}
	return result, nil
}
