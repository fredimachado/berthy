package deploy

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"kedgr/internal/api"
)

// holdingObserver blocks every end until release is closed: the operation's goroutine is still running, after the state
// holds its outcome.
type holdingObserver struct {
	recordingObserver
	release chan struct{}
	entered chan struct{}
}

func (h *holdingObserver) OperationEnded(ctx context.Context, e OperationEvent) {
	close(h.entered)
	<-h.release
	h.recordingObserver.OperationEnded(ctx, e)
}

// TestDrainReturnsWhenTheOperationsHaveEnded: Drain is how the agent, and a test, learns that no operation goroutine is left to
// touch the store.
func TestDrainReturnsWhenTheOperationsHaveEnded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := openStore(t)
		obs := &holdingObserver{release: make(chan struct{}), entered: make(chan struct{})}
		var release sync.Once
		engine1 := &boundFake{}
		c := &Controller{Engine: engine1, Hosts: hostOf(engine1), Store: s, Environment: "prod", Observer: obs, rolloutHold: new(time.Duration)}
		m := dockerManifest(nil)
		op, _, err := c.Admit(context.Background(), Actor{ID: "ci"}, Request{DeployRequest: api.DeployRequest{RequestID: "wait", App: "web", Version: "sha256:" + strings.Repeat("a", 64), Manifest: m}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			release.Do(func() { close(obs.release) })
			ctx, cancel := context.WithTimeout(context.Background(), testWait)
			defer cancel()
			if err := c.Drain(ctx); err != nil {
				t.Errorf("drain during cleanup: %v", err)
			}
		})
		select {
		case <-obs.entered:
		case <-time.After(testWait):
			t.Fatal("observer did not receive the end")
		}
		got, err := s.Operation(context.Background(), op.ID)
		if err != nil || got.State != "succeeded" {
			t.Fatalf("state %+v: %v", got, err)
		}
		cancelled, cancel := context.WithCancel(context.Background())
		defer cancel()
		drained := make(chan error, 1)
		go func() { drained <- c.Drain(cancelled) }()
		synctest.Wait()
		select {
		case err := <-drained:
			t.Fatalf("Drain returned while worker blocked: %v", err)
		default:
		}
		cancel()
		select {
		case err := <-drained:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Drain while worker blocked: %v", err)
			}
		case <-time.After(testWait):
			t.Fatal("Drain did not return after cancellation")
		}
		release.Do(func() { close(obs.release) })
		long, cancelLong := context.WithTimeout(context.Background(), testWait)
		defer cancelLong()
		if err = c.Drain(long); err != nil {
			t.Fatalf("Drain after the operation ended: %v", err)
		}
		if n := len(obs.ended); n != 1 {
			t.Fatalf("the observer heard %d ends before Drain returned, want 1", n)
		}
	})
}

// TestDrainOfAControllerThatAdmittedNothingReturnsAtOnce: the zero value is ready, as the other fields of a Controller are.
func TestDrainOfAControllerThatAdmittedNothingReturnsAtOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := (&Controller{}).Drain(ctx); err != nil {
		t.Fatal(err)
	}
}
