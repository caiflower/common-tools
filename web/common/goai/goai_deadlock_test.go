package goai

import (
	"sync"
	"testing"
	"time"
)

type concurrentSample struct {
	Name string `json:"name"`
}

// TestOpenApiV3StringConcurrentWithAddDoesNotDeadlock verifies String uses pointer receiver without copying mu.
func TestOpenApiV3StringConcurrentWithAddDoesNotDeadlock(t *testing.T) {
	oai := New()

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				_ = oai.Add(AddInput{Object: concurrentSample{}})
			}
		}
	}()

	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			_ = oai.String()
		}
		close(stop)
	}()

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("OpenApiV3.String deadlocked while racing with Add")
	}
}
