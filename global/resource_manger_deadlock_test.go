package global

import (
	"sync"
	"testing"
	"time"
)

// TestResourceManagerBeginSignalDoesNotLeakLock verifies concurrent beginSignal calls always unlock.
func TestResourceManagerBeginSignalDoesNotLeakLock(t *testing.T) {
	m := newTestManager()

	const goroutines = 16
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func() {
			defer wg.Done()
			<-start
			m.beginSignal()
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

// TestResourceManagerStartCanRegisterChildResource verifies Start runs outside rm.lock.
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
	case <-time.After(2 * time.Second):
		t.Fatal("resourceManger deadlocked when Start registered a child resource")
	}
}
