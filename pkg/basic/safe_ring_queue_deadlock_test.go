package basic

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestSafeRingQueueBlockEnqueueContextUnblocksOnCancel verifies BlockEnqueueContext returns when ctx is canceled.
func TestSafeRingQueueBlockEnqueueContextUnblocksOnCancel(t *testing.T) {
	q := NewSafeRingQueue(1)
	if err := q.Enqueue("first"); err != nil {
		t.Fatalf("Enqueue failed: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- q.BlockEnqueueContext(ctx, "second")
	}()

	time.Sleep(20 * time.Millisecond)
	cancel()

	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("BlockEnqueueContext remained blocked after context cancellation")
	}
}
