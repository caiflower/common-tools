package global

import (
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestResourceManagerBeginSignalDoesNotLeakLock verifies concurrent beginSignal calls always unlock and only one succeeds.
func TestResourceManagerBeginSignalDoesNotLeakLock(t *testing.T) {
	m := newTestManager()

	const goroutines = 16
	start := make(chan struct{})
	var winners atomic.Int32
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func() {
			defer wg.Done()
			<-start
			if _, ok := m.beginSignal(); ok {
				winners.Add(1)
			}
		}()
	}
	close(start)

	done := make(chan struct{})
	go func() {
		wg.Wait()
		m.Add(&closeResource{name: "after-signal", ev: &events{}})
		m.finishSignal()
		close(done)
	}()

	select {
	case <-done:
		if got := winners.Load(); got != 1 {
			t.Fatalf("expected exactly 1 beginSignal winner, got %d", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("resourceManger deadlocked after concurrent beginSignal")
	}
}

type childRegisteringDaemon struct {
	m  *resourceManger
	ev *events
}

func (d *childRegisteringDaemon) Name() string { return "parent" }
func (d *childRegisteringDaemon) Start() error {
	d.m.AddWithOrder(&closeResource{name: "child", ev: d.ev}, 10)
	return nil
}
func (d *childRegisteringDaemon) Close() { d.ev.add("close:parent") }

// TestResourceManagerStartCanRegisterChildResource verifies Start runs outside rm.lock and closes child in order.
func TestResourceManagerStartCanRegisterChildResource(t *testing.T) {
	ev := &events{}
	m := newTestManager()
	m.AddDaemon(&childRegisteringDaemon{m: m, ev: ev})

	resources, ok := m.beginSignal()
	if !ok {
		t.Fatal("expected beginSignal to succeed")
	}

	done := make(chan struct{})
	go func() {
		for _, r := range resources {
			if err := r.Start(); err != nil {
				t.Errorf("Start failed: %v", err)
			}
		}
		m.destroy()
		m.finishSignal()
		close(done)
	}()

	select {
	case <-done:
		want := []string{"close:child", "close:parent"}
		if got := ev.snapshot(); !reflect.DeepEqual(got, want) {
			t.Fatalf("close order = %v, want %v", got, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("resourceManger deadlocked when Start registered a child resource")
	}
}
