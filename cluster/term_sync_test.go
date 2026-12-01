/*
 * Copyright 2025 caiflower Authors
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package cluster

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caiflower/common-tools/cluster/proto"
	"github.com/caiflower/common-tools/pkg/logger"
	"github.com/stretchr/testify/assert"
)

func newTermTestCluster(t *testing.T) *Cluster {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	local := newNode("127.0.0.1:9000", "node-0", 1)
	c := &Cluster{
		config:     &Config{Timeout: time.Second},
		curNode:    local,
		allNode:    &sync.Map{},
		aliveNodes: &sync.Map{},
		votesMap:   make(map[int]string),
		votesLock:  &sync.Mutex{},
		ctx:        ctx,
		cancelFunc: cancel,
		logger:     logger.NewLogger(&logger.Config{Level: "FATAL"}),
	}
	c.allNode.Store(local.name, local)
	c.aliveNodes.Store(local.name, local)
	return c
}

func TestAdvanceTermIsMonotonic(t *testing.T) {
	c := newTermTestCluster(t)
	c.term.Store(10)

	c.advanceTerm(5)
	assert.Equal(t, 10, c.GetMyTerm(), "must never move backwards")

	c.advanceTerm(10)
	assert.Equal(t, 10, c.GetMyTerm())

	c.advanceTerm(42)
	assert.Equal(t, 42, c.GetMyTerm())

	var wg sync.WaitGroup
	for i := 1; i <= 200; i++ {
		wg.Add(1)
		go func(term int64) {
			defer wg.Done()
			c.advanceTerm(term)
		}(int64(i * 10))
	}
	wg.Wait()
	assert.Equal(t, 2000, c.GetMyTerm(), "concurrent advances must settle on the max")
}

// TestAskVoteAdoptsHigherTerm: a lagging node must adopt the term of a higher-term AskVote.
func TestAskVoteAdoptsHigherTerm(t *testing.T) {
	c := newTermTestCluster(t)
	c.term.Store(3)
	s := newClusterServiceServer(c)

	resp, err := s.AskVote(context.Background(), &proto.AskVoteRequest{NodeName: "node-1", Term: 100})
	assert.NoError(t, err)
	assert.True(t, resp.Success)
	assert.Equal(t, "node-1", resp.VoteNodeName)
	assert.Equal(t, 100, c.GetMyTerm(), "local term must catch up to the requester's term")

	_, err = s.AskVote(context.Background(), &proto.AskVoteRequest{NodeName: "node-1", Term: 50})
	assert.NoError(t, err)
	assert.Equal(t, 100, c.GetMyTerm())
}

// TestBroadcastLeaderUnknownLeaderAdvancesTerm: an unknown leader is rejected but the term still advances.
func TestBroadcastLeaderUnknownLeaderAdvancesTerm(t *testing.T) {
	c := newTermTestCluster(t)
	c.term.Store(3)
	s := newClusterServiceServer(c)

	resp, err := s.BroadcastLeader(context.Background(), &proto.BroadcastLeaderRequest{
		NodeName:       "node-1",
		LeaderNodeName: "node-1",
		Term:           100,
	})
	assert.NoError(t, err)
	assert.False(t, resp.Success, "unknown leader must not be accepted")
	assert.Equal(t, 100, c.GetMyTerm())
	assert.Nil(t, c.GetLeaderNode())
}

// TestSignLeaderNeverLowersTerm checks that signing a leader concurrently with term advances never moves the term backwards.
func TestSignLeaderNeverLowersTerm(t *testing.T) {
	c := newTermTestCluster(t)
	peer := newNode("127.0.0.1:9001", "node-1", 1)
	c.allNode.Store(peer.name, peer)
	c.aliveNodes.Store(peer.name, peer)

	var wg sync.WaitGroup
	for i := 1; i <= 200; i++ {
		wg.Add(2)
		go func(term int64) {
			defer wg.Done()
			c.advanceTerm(term)
		}(int64(i * 10))
		go func(term int) {
			defer wg.Done()
			c.signLeader(peer, term)
		}(i)
	}
	wg.Wait()
	assert.Equal(t, 2000, c.GetMyTerm())
}

// TestBroadcastLeaderRejectsWhenSignFails checks that a closed cluster does not acknowledge a leader it did not sign.
func TestBroadcastLeaderRejectsWhenSignFails(t *testing.T) {
	c := newTermTestCluster(t)
	peer := newNode("127.0.0.1:9001", "node-1", 1)
	c.allNode.Store(peer.name, peer)
	c.aliveNodes.Store(peer.name, peer)
	atomic.StoreUint32(&c.state, closed)

	resp, err := newClusterServiceServer(c).BroadcastLeader(context.Background(), &proto.BroadcastLeaderRequest{
		NodeName:       "node-1",
		LeaderNodeName: "node-1",
		Term:           5,
	})
	assert.NoError(t, err)
	assert.False(t, resp.Success)
	assert.Nil(t, c.GetLeaderNode())
}

// TestHeartbeatExitKeepsNewRunStreams checks that a stale heartbeat loop only stops its own stream manager.
func TestHeartbeatExitKeepsNewRunStreams(t *testing.T) {
	c := newTermTestCluster(t)
	oldRun := newHeartbeatStreamManager(c)
	newRun := newHeartbeatStreamManager(c)
	var stopped atomic.Bool
	newRun.streams.Store("node-1", &streamEntry{cancel: func() { stopped.Store(true) }})
	c.heartbeatStreams.Store(newRun)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.heartbeat(ctx, oldRun)

	assert.False(t, stopped.Load())
}

// TestClosedClusterIsNotResurrected checks that signLeader and releaseLeader never move a closed cluster out of closed.
func TestClosedClusterIsNotResurrected(t *testing.T) {
	c := newTermTestCluster(t)
	peer := newNode("127.0.0.1:9001", "node-1", 1)
	c.allNode.Store(peer.name, peer)
	c.aliveNodes.Store(peer.name, peer)
	atomic.StoreUint32(&c.state, closed)

	assert.False(t, c.signLeader(peer, 10))
	assert.False(t, c.signLeader(c.curNode, 10))
	c.releaseLeader()

	assert.True(t, c.IsClosed())
	assert.Nil(t, c.GetLeaderNode())
}
