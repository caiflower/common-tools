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

	// Pre-canceled context returns immediately.
	preCanceled, preCancel := context.WithCancel(context.Background())
	preCancel()
	if err := q.BlockEnqueueContext(preCanceled, "pre"); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled for pre-canceled ctx, got %v", err)
	}

	// Two concurrent waiters: canceling one must not prevent the other from enqueuing on Dequeue.
	ctx1, cancel1 := context.WithCancel(context.Background())
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()

	errCh1 := make(chan error, 1)
	errCh2 := make(chan error, 1)
	go func() { errCh1 <- q.BlockEnqueueContext(ctx1, "second") }()
	go func() { errCh2 <- q.BlockEnqueueContext(ctx2, "third") }()

	time.Sleep(20 * time.Millisecond)
	cancel1()

	select {
	case err := <-errCh1:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("BlockEnqueueContext remained blocked after context cancellation")
	}

	if _, err := q.Dequeue(); err != nil {
		t.Fatalf("Dequeue failed: %v", err)
	}

	select {
	case err := <-errCh2:
		if err != nil {
			t.Fatalf("expected second waiter to succeed after Dequeue, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second BlockEnqueueContext waiter was not woken up after Dequeue")
	}
}
