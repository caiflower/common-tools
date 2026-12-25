package v2

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/IBM/sarama"
	xkafka "github.com/caiflower/common-tools/kafka"
)

type stubClaim struct {
	topic     string
	partition int32
	msgs      chan *sarama.ConsumerMessage
}

func (s *stubClaim) Topic() string                            { return s.topic }
func (s *stubClaim) Partition() int32                         { return s.partition }
func (s *stubClaim) InitialOffset() int64                     { return 0 }
func (s *stubClaim) HighWaterMarkOffset() int64               { return 0 }
func (s *stubClaim) Messages() <-chan *sarama.ConsumerMessage { return s.msgs }

type stubSession struct {
	ctx context.Context
}

func (s *stubSession) Claims() map[string][]int32                                        { return nil }
func (s *stubSession) MemberID() string                                                  { return "m1" }
func (s *stubSession) GenerationID() int32                                               { return 1 }
func (s *stubSession) MarkOffset(string, int32, int64, string)                           {}
func (s *stubSession) Commit()                                                           {}
func (s *stubSession) ResetOffset(string, int32, int64, string)                          {}
func (s *stubSession) MarkMessage(*sarama.ConsumerMessage, string)                       {}
func (s *stubSession) Context() context.Context                                          { return s.ctx }

// TestConsumeClaimUnblocksOnCloseWhenQueueFull verifies Close wakes up ConsumeClaim blocked on a full partition queue without data races.
func TestConsumeClaimUnblocksOnCloseWhenQueueFull(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	client := &KafkaClient{
		cfg: &xkafka.Config{
			Name:               "close-deadlock-test",
			ConsumerWorkerNum:  1,
			ConsumerQueueSize:  1,
			ConsumerRetryCount: 2,
		},
		ctx:        ctx,
		cancelFunc: cancel,
		msgChan:    make(chan *msgItem, 4),
		closeChan:  make(chan struct{}, 1),
	}
	client.running.Store(true)

	// Start worker that intentionally fails once so a retry goroutine is spawned.
	var retrySpawned sync.WaitGroup
	retrySpawned.Add(1)
	var once sync.Once
	go client.consume(func(message interface{}) error {
		once.Do(retrySpawned.Done)
		return errors.New("transient error")
	})

	claim := &stubClaim{
		topic:     "test-topic",
		partition: 0,
		msgs:      make(chan *sarama.ConsumerMessage, 2),
	}
	claim.msgs <- &sarama.ConsumerMessage{Topic: "test-topic", Partition: 0, Offset: 1, Value: []byte("a")}
	claim.msgs <- &sarama.ConsumerMessage{Topic: "test-topic", Partition: 0, Offset: 2, Value: []byte("b")}

	sessionCtx, sessionCancel := context.WithCancel(context.Background())
	defer sessionCancel()

	handler := &consumerGroupHandler{KafkaClient: client}
	claimDone := make(chan error, 1)
	go func() {
		claimDone <- handler.ConsumeClaim(&stubSession{ctx: sessionCtx}, claim)
	}()

	// Wait until the first message triggers a retry goroutine and the second blocks on the full queue (cap=1).
	retrySpawned.Wait()
	time.Sleep(30 * time.Millisecond)

	closeDone := make(chan struct{})
	go func() {
		client.Close()
		close(closeDone)
	}()

	select {
	case <-closeDone:
	case <-time.After(3 * time.Second):
		t.Fatal("KafkaClient.Close timed out")
	}

	select {
	case err := <-claimDone:
		if err != nil {
			t.Fatalf("ConsumeClaim returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ConsumeClaim remained deadlocked on full queue after Close")
	}
}
