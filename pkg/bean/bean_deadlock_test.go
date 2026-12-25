package bean

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

type testDeadlockIface interface {
	Do()
}

type testDeadlockImpl struct{}

func (*testDeadlockImpl) Do() {}

type testDeadlockHolder struct {
	Impl testDeadlockIface `autowired:""`
}

// TestIocConcurrentSetBeanDoesNotDeadlock verifies Ioc does not hold recursive RLock across writeBean.
func TestIocConcurrentSetBeanDoesNotDeadlock(t *testing.T) {
	ClearBeans()
	t.Cleanup(ClearBeans)

	AddBean(&testDeadlockImpl{})

	stop := make(chan struct{})
	var writerWG sync.WaitGroup
	writerWG.Add(1)
	go func() {
		defer writerWG.Done()
		for {
			select {
			case <-stop:
				return
			default:
				SetBeanOverwrite("concurrent-writer", &testDeadlockImpl{})
				RemoveBean("concurrent-writer")
			}
		}
	}()

	done := make(chan struct{})
	go func() {
		for round := 0; round < 50; round++ {
			for i := 0; i < 10; i++ {
				SetBeanOverwrite(fmt.Sprintf("holder-%d", i), &testDeadlockHolder{})
			}
			Ioc()
		}
		close(done)
	}()

	select {
	case <-done:
		close(stop)
		writerWG.Wait()
	case <-time.After(3 * time.Second):
		close(stop)
		t.Fatal("Ioc deadlocked with concurrent SetBeanOverwrite/RemoveBean")
	}
}
