package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"berthy/internal/agentclient"
	"berthy/internal/api"
)

var errLockWaitTerminal = errors.New("terminal event")

// leasePoll is how often a lock wait reads the lock again while a deploy run holds it between two apps.
const leasePoll = time.Second

type lockWaitMessage string

func (e lockWaitMessage) Error() string { return string(e) }

// waitForDeployLock follows the operation that holds the lock and then sends the change again. send is the send that
// sendCommand made, so a retry whose answer is lost is resent with the same bytes.
func waitForDeployLock(ctx context.Context, client *http.Client, target *agentclient.Target, send func() (agentclient.Result, error), f commandFlags, result agentclient.Result, errout io.Writer) (agentclient.Result, error) {
	duration, err := time.ParseDuration(f.lockWait)
	if err != nil || duration <= 0 {
		return result, lockWaitMessage("--lock-wait requires a positive duration")
	}
	waitCtx, cancel := context.WithTimeout(ctx, duration)
	defer cancel()
	deadline, _ := waitCtx.Deadline()
	holder := ""
	waitingOn := "" // the holder and run progress of the last waiting line printed for an idle run lease
	retry := func() (agentclient.Result, error) {
		if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
			return result, lockWaitMessage(fmt.Sprintf("deploy lock still held by %s after %s", holder, f.lockWait))
		}
		if err := waitCtx.Err(); err != nil {
			return result, err
		}
		return send()
	}
	for result.Status == http.StatusConflict {
		status, err := askAgent(waitCtx, client, agentURL(target.Base, target.Prefix, "lock"), target.Token, http.MethodGet, nil)
		if err != nil {
			if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
				return result, lockWaitMessage(fmt.Sprintf("deploy lock still held by %s after %s", holder, f.lockWait))
			}
			return result, err
		}
		var lock api.LockStatus
		var fields map[string]json.RawMessage
		if status.Status != http.StatusOK || json.Unmarshal(status.Data, &lock) != nil || json.Unmarshal(status.Data, &fields) != nil || (string(fields[api.JSONField[api.LockStatus]("Locked")]) != "true" && string(fields[api.JSONField[api.LockStatus]("Locked")]) != "false") {
			return result, agentclient.ErrInvalidResponse
		}
		if string(fields[api.JSONField[api.LockStatus]("Locked")]) == "false" {
			return retry()
		}
		if lock.Holder != nil {
			holder = *lock.Holder
		}
		if lock.OperationID == nil || *lock.OperationID == "" {
			if lock.Run == nil {
				return result, nil // a manual lock refuses at once
			}
			// The key leaves out the remaining time, so an unchanged lease prints one line, not one per poll.
			if key := holder + "\x00" + runProgress(*lock.Run); key != waitingOn {
				waitingOn = key
				if !f.json {
					fmt.Fprintf(errout, "waiting for deploy lock held by %s (%s, %s left)\n", safeSecretText(holder, target.Token), runProgress(*lock.Run), time.Until(deadline))
				}
			}
			timer := time.NewTimer(leasePoll)
			select {
			case <-timer.C:
			case <-waitCtx.Done():
				timer.Stop()
				if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
					return result, lockWaitMessage(fmt.Sprintf("deploy lock still held by %s after %s", holder, f.lockWait))
				}
				return result, waitCtx.Err()
			}
			continue
		}
		waitingOn = ""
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
				return result, lockWaitMessage(fmt.Sprintf("deploy lock still held by %s after %s", holder, f.lockWait))
			}
			if err != nil {
				return result, err
			}
			if stream.Status != http.StatusOK {
				return result, lockWaitMessage(agentclient.Message(stream.Status, stream.Data))
			}
		}
		result, err = retry()
		if err != nil {
			return result, err
		}
	}
	return result, nil
}
