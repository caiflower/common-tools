package metric

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var metricTestRunID atomic.Int64

// TestSaveMetricConcurrentFirstInitDoesNotLeakLock verifies concurrent first-time path registration unlocks properly.
func TestSaveMetricConcurrentFirstInitDoesNotLeakLock(t *testing.T) {
	const (
		rounds     = 20
		goroutines = 32
	)
	runID := metricTestRunID.Add(1)

	for r := 0; r < rounds; r++ {
		racePath := fmt.Sprintf("/test/run-%d-race-path-%d", runID, r)
		nextPath := fmt.Sprintf("/test/run-%d-next-path-%d", runID, r)

		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(goroutines)
		for i := 0; i < goroutines; i++ {
			go func() {
				defer wg.Done()
				<-start
				SaveMetric("test-web", "200", "POST", racePath, 0.05)
			}()
		}
		close(start)

		done := make(chan struct{})
		go func() {
			wg.Wait()
			SaveMetric("test-web", "200", "POST", nextPath, 0.1)
			close(done)
		}()

		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatalf("SaveMetric deadlocked after concurrent first init on %s -> %s", racePath, nextPath)
		}
	}
}
