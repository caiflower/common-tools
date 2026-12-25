package client

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/caiflower/common-tools/web/protocol"
)

// TestClientHostClientConfigHookDoesNotDeadlockOrLeakLock verifies HostClientConfigHook runs outside c.mLock.
func TestClientHostClientConfigHookDoesNotDeadlockOrLeakLock(t *testing.T) {
	sentinel := errors.New("stop after hook")
	var c *Client
	var err error

	c, err = NewClient(WithHostClientConfigHook(func(_ interface{}) error {
		// Re-entering Client inside the hook would deadlock if c.mLock were held.
		c.CloseIdleConnections()
		return sentinel
	}))
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}

	req := protocol.AcquireRequest()
	resp := protocol.AcquireResponse()
	defer protocol.ReleaseRequest(req)
	defer protocol.ReleaseResponse(resp)
	req.SetRequestURI("http://127.0.0.1:1/test")

	done := make(chan error, 1)
	go func() {
		done <- c.Do(context.Background(), req, resp)
	}()

	select {
	case gotErr := <-done:
		if !errors.Is(gotErr, sentinel) {
			t.Fatalf("expected sentinel error, got %v", gotErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Client.Do deadlocked when HostClientConfigHook called CloseIdleConnections")
	}

	// Verify panic in HostClientConfigHook does not leak c.mLock.
	c2, err := NewClient(WithHostClientConfigHook(func(_ interface{}) error {
		panic("boom")
	}))
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}

	func() {
		defer func() { _ = recover() }()
		_ = c2.Do(context.Background(), req, resp)
	}()

	unlockDone := make(chan struct{})
	go func() {
		c2.CloseIdleConnections()
		close(unlockDone)
	}()

	select {
	case <-unlockDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Client.mLock leaked after panic in HostClientConfigHook")
	}
}
