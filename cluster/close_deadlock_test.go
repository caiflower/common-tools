package cluster

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caiflower/common-tools/pkg/logger"
)

type reentrantCloseTracker struct {
	c                 *Cluster
	closeOnStart      bool
	started           atomic.Bool
	stoppedLeading    atomic.Int32
	stoppedFollowing  atomic.Int32
	closed            atomic.Int32
	startedNotifyChan chan struct{}
}

var _ JobTracker = (*reentrantCloseTracker)(nil)

func (r *reentrantCloseTracker) Name() string { return "reentrant-close-tracker" }
func (r *reentrantCloseTracker) OnStartedLeading() {
	r.started.Store(true)
	if r.startedNotifyChan != nil {
		select {
		case <-r.startedNotifyChan:
		default:
			close(r.startedNotifyChan)
		}
	}
	if r.closeOnStart {
		// Calling Close from inside a JobTracker callback must not deadlock against c.lock or closeFinished.
		r.c.Close()
	}
}
func (r *reentrantCloseTracker) OnStoppedLeading()         { r.stoppedLeading.Add(1) }
func (r *reentrantCloseTracker) OnStartedFollowing(string) {}
func (r *reentrantCloseTracker) OnStoppedFollowing()       { r.stoppedFollowing.Add(1) }
func (r *reentrantCloseTracker) Close()                    { r.closed.Add(1) }

func newTestClusterWithConsumer(bufSize int, tracker *reentrantCloseTracker) (*Cluster, chan *event, chan struct{}) {
	initMetrics()

	ctx, cancel := context.WithCancel(context.Background())
	curNode := &Node{name: "node-1"}
	events := make(chan *event, bufSize)
	closeFinished := make(chan struct{})

	c := &Cluster{
		config:        &Config{Enable: "true", Mode: modeSingle},
		logger:        logger.DefaultLogger(),
		lock:          &sync.Mutex{},
		allNode:       &sync.Map{},
		aliveNodes:    &sync.Map{},
		jobTrackers:   &sync.Map{},
		curNode:       curNode,
		leaderNode:    curNode,
		state:         leader,
		ctx:           ctx,
		cancelFunc:    cancel,
		events:        events,
		closeFinished: closeFinished,
	}
	tracker.c = c
	c.jobTrackers.Store("t", tracker)
	return c, events, closeFinished
}

// TestClusterCloseWithFullEventQueueDoesNotDeadlock verifies Close neither blocks on a full events channel
// nor deadlocks when racing with a reentrant JobTracker callback.
func TestClusterCloseWithFullEventQueueDoesNotDeadlock(t *testing.T) {
	tracker := &reentrantCloseTracker{closeOnStart: true}
	c, events, closeFinished := newTestClusterWithConsumer(2, tracker)

	// Fill the bounded events channel completely before Close.
	events <- &event{name: eventNameSignMaster, clusterStat: leader, nodeName: "node-1", leaderName: "node-1"}
	events <- &event{name: eventNameElectionStart, clusterStat: leader, nodeName: "node-1"}

	go c.consumeEvent(events, closeFinished)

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
		if got := tracker.stoppedLeading.Load(); got != 1 {
			t.Fatalf("expected OnStoppedLeading to fire once on Close, got %d", got)
		}
		if got := tracker.closed.Load(); got != 1 {
			t.Fatalf("expected tracker.Close to fire once on Close, got %d", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Cluster.Close deadlocked with full event queue / leaderNode / reentrant tracker")
	}
}

// TestClusterReentrantCloseFromCallbackDoesNotSelfDeadlock verifies calling Close solely from inside
// consumeEvent does not self-deadlock waiting for closeFinished and still runs shutdown callbacks.
func TestClusterReentrantCloseFromCallbackDoesNotSelfDeadlock(t *testing.T) {
	tracker := &reentrantCloseTracker{closeOnStart: true}
	c, events, closeFinished := newTestClusterWithConsumer(2, tracker)

	events <- &event{name: eventNameSignMaster, clusterStat: leader, nodeName: "node-1", leaderName: "node-1"}
	go c.consumeEvent(events, closeFinished)

	select {
	case <-closeFinished:
		if !tracker.started.Load() {
			t.Fatal("expected OnStartedLeading to run")
		}
		if got := tracker.stoppedLeading.Load(); got != 1 {
			t.Fatalf("expected OnStoppedLeading to fire once, got %d", got)
		}
		if got := tracker.closed.Load(); got != 1 {
			t.Fatalf("expected tracker.Close to fire once, got %d", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("reentrant Cluster.Close from JobTracker callback self-deadlocked")
	}
}

// TestClusterCloseDispatchesUnsignEvenIfLeaderAlreadyCleared verifies OnStoppedLeading is not lost when
// releaseLeader clears leaderNode right before Close drops its unsign event.
func TestClusterCloseDispatchesUnsignEvenIfLeaderAlreadyCleared(t *testing.T) {
	startedCh := make(chan struct{})
	tracker := &reentrantCloseTracker{startedNotifyChan: startedCh}
	c, events, closeFinished := newTestClusterWithConsumer(4, tracker)

	go c.consumeEvent(events, closeFinished)
	events <- &event{name: eventNameSignMaster, clusterStat: leader, nodeName: "node-1", leaderName: "node-1"}

	select {
	case <-startedCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for OnStartedLeading")
	}

	// Simulate releaseLeader having cleared leaderNode before Close runs.
	c.clearLeaderOnClose()
	c.Close()

	if got := tracker.stoppedLeading.Load(); got != 1 {
		t.Fatalf("expected OnStoppedLeading to fire once on Close, got %d", got)
	}
}

// TestClusterCloseDoesNotSpuriouslyUnsignUnstartedLeader verifies OnStoppedLeading does not fire if
// leaderNode was assigned before Close but OnStartedLeading was never dispatched.
func TestClusterCloseDoesNotSpuriouslyUnsignUnstartedLeader(t *testing.T) {
	tracker := &reentrantCloseTracker{}
	c, events, closeFinished := newTestClusterWithConsumer(4, tracker)

	go c.consumeEvent(events, closeFinished)
	c.Close()

	if got := tracker.stoppedLeading.Load(); got != 0 {
		t.Fatalf("expected OnStoppedLeading not to fire when OnStartedLeading never ran, got %d", got)
	}
}
