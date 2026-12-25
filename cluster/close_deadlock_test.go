package cluster

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caiflower/common-tools/pkg/logger"
)

type reentrantCloseTracker struct {
	c       *Cluster
	started atomic.Bool
}

var _ JobTracker = (*reentrantCloseTracker)(nil)

func (r *reentrantCloseTracker) Name() string { return "reentrant-close-tracker" }
func (r *reentrantCloseTracker) OnStartedLeading() {
	r.started.Store(true)
	// Calling Close from inside a JobTracker callback must not deadlock against c.lock.
	r.c.Close()
}
func (r *reentrantCloseTracker) OnStoppedLeading()         {}
func (r *reentrantCloseTracker) OnStartedFollowing(string) {}
func (r *reentrantCloseTracker) OnStoppedFollowing()       {}
func (r *reentrantCloseTracker) Close()                    {}

// TestClusterCloseWithFullEventQueueDoesNotDeadlock verifies Close neither blocks on a full events channel nor deadlocks with JobTracker callbacks.
func TestClusterCloseWithFullEventQueueDoesNotDeadlock(t *testing.T) {
	initMetrics()

	c := &Cluster{
		config:      &Config{Enable: "true", Mode: modeSingle},
		logger:      logger.DefaultLogger(),
		lock:        &sync.Mutex{},
		allNode:     &sync.Map{},
		aliveNodes:  &sync.Map{},
		jobTrackers: &sync.Map{},
	}
	c.curNode = &Node{name: "node-1"}
	c.state = follower

	events := make(chan *event, 2)
	closeSuccess := make(chan bool)
	c.events = events
	c.closeSuccess = closeSuccess

	tracker := &reentrantCloseTracker{c: c}
	c.jobTrackers.Store("t", tracker)

	// Fill the bounded events channel completely before Close.
	events <- &event{name: eventNameSignMaster, clusterStat: leader, nodeName: "node-1", leaderName: "node-1"}
	events <- &event{name: eventNameElectionStart, clusterStat: leader, nodeName: "node-1"}

	go c.consumeEvent(events, closeSuccess)

	done := make(chan struct{})
	go func() {
		c.Close()
		close(done)
	}()

	select {
	case <-done:
		if !tracker.started.Load() {
			t.Fatal("expected reentrant JobTracker callback to run before Close completed")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Cluster.Close deadlocked with full event queue / reentrant tracker")
	}
}
