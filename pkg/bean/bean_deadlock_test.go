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
	for i := 0; i < 20; i++ {
		SetBean(fmt.Sprintf("holder-%d", i), &testDeadlockHolder{})
	}

	stop := make(chan struct{})
	var writerWG sync.WaitGroup
	writerWG.Add(1)
	go func() {
		defer writerWG.Done()
		for i := 0; ; i++ {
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
		for i := 0; i < 50; i++ {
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
