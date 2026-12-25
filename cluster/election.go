/*
 * Copyright 2024 caiflower Authors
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
	"errors"
	"math/rand"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caiflower/common-tools/cluster/proto"
	"github.com/caiflower/common-tools/pkg/e"
)

func (c *Cluster) getQuorum() int {
	totalNodes := max(c.GetAllNodeCount(), c.GetAliveNodeCount())
	if totalNodes == 0 {
		return 1
	}
	return totalNodes/2 + 1
}

func (c *Cluster) fighting() {
	c.fightingWithRetry(0)
}

func (c *Cluster) fightingWithRetry(retryCount int) {
	const alertThreshold = 5

	defer e.OnError("cluster fighting")

	if c.IsReady() || c.IsClose() {
		return
	}

	if !atomic.CompareAndSwapUint32(&c.fightingState, 0, 1) {
		return
	}
	defer atomic.StoreUint32(&c.fightingState, 0)

	if c.IsReady() || c.IsClose() {
		return
	}

	if retryCount >= alertThreshold {
		c.logger.Warn("[cluster] high election retry count: %d for node %s", retryCount, c.GetMyName())
	}

	defer c.onFightingExit(retryCount)

	c.curNode.clean()
	c.releaseLeader()

	if c.discoverExistingLeader() {
		return
	}

	// 随机休眠，避免所有节点同时开始竞选
	time.Sleep(time.Duration(rand.Intn(50)) * time.Millisecond)

	if c.IsReady() || c.IsClose() {
		return
	}

	nextTerm := int(c.term.Add(1))
	c.logger.Info("[cluster] node %s term %d begin requesting votes", c.curNode.name, nextTerm)
	c.createEvent(eventNameElectionStart, "")
	defer func() {
		c.logger.Info("[cluster] vote finished, alive=%d, nodes=%v, total=%d", c.GetAliveNodeCount(), c.GetAliveNodeNames(), c.GetAllNodeCount())
		c.createEvent(eventNameElectionFinish, c.GetLeaderName())
	}()

	c.runVoteElection(nextTerm)
}

func (c *Cluster) onFightingExit(retryCount int) {
	if c.GetLeaderNode() != nil {
		c.logger.Info("[cluster] node %s term %d election finished, leader=%s", c.curNode.name, c.term.Load(), c.GetLeaderName())
		return
	}

	atomic.CompareAndSwapUint32(&c.state, candidate, follower)
	if c.IsClose() {
		return
	}

	// 指数退避，上限 200ms，避免大规模节点同时重试造成风暴
	backoff := min(time.Duration((retryCount+1)*(retryCount+1))*20*time.Millisecond, 200*time.Millisecond)
	c.logger.Debug("[cluster] election failed, retry %d after %v", retryCount+1, backoff)
	time.Sleep(backoff)
	go c.fightingWithRetry(retryCount + 1)
}

func findHighestTermLeader(messages []*proto.AskLeaderResponse) (leaderName string, maxTerm int32) {
	for _, message := range messages {
		if !message.Success || message.Term < maxTerm {
			continue
		}
		maxTerm = message.Term
		if message.LeaderNodeName != "" {
			leaderName = message.LeaderNodeName
		}
	}
	return leaderName, maxTerm
}

// discoverExistingLeader queries peer nodes for an active leader before starting a vote.
// It returns true if a leader was adopted or the cluster is already ready/closed.
func (c *Cluster) discoverExistingLeader() bool {
	sleepTimes := 1
	for {
		if c.IsReady() || c.IsClose() {
			return true
		}

		c.reconnect()

		count := c.GetAliveNodeCount()
		quorum := c.getQuorum()
		c.logger.Info("[cluster] node %s, alive=%d, quorum=%d", c.curNode.name, count, quorum)

		if count < quorum {
			if sleepTimes%10 == 0 {
				c.logger.Warn("[cluster] alive=%d, not enough nodes for election", count)
			}
			sleepTimes++
			time.Sleep(time.Duration(rand.Intn(20)) * time.Millisecond)
			continue
		}

		messages := c.askLeaderFromNodes(500*time.Millisecond, c.curNode.name, int(c.term.Load()))
		leaderName, maxTerm := findHighestTermLeader(messages)

		if leaderName != "" {
			node, isAlive := c.findNode(leaderName)
			if (isAlive || leaderName == c.curNode.name) && node != nil && c.signLeader(node, int(maxTerm)) {
				return true
			}
		}

		if len(messages) < quorum {
			return false
		}

		if int(maxTerm) >= c.GetMyTerm() {
			c.logger.Info("[cluster] update term to %d from other node", maxTerm)
			c.advanceTerm(int64(maxTerm))
			return false
		}

		time.Sleep(time.Duration(rand.Intn(20)) * time.Millisecond)
	}
}

func (c *Cluster) runVoteElection(nextTerm int) {
	sleepTimes := 1
	for {
		if c.IsReady() || c.IsClose() {
			c.logger.Debug("[cluster] cluster is ready or closed, skip voting")
			return
		}

		c.reconnect()

		count := c.GetAliveNodeCount()
		quorum := c.getQuorum()
		c.logger.Info("[cluster] node %s, alive=%d, quorum=%d", c.curNode.name, count, quorum)

		if count >= quorum {
			c.attemptVoteAndBroadcast(nextTerm, quorum)
			return
		}

		if sleepTimes%10 == 0 {
			c.logger.Warn("[cluster] alive=%d, not enough nodes for election", count)
		}
		sleepTimes++
		time.Sleep(time.Duration(rand.Intn(100)) * time.Millisecond)
	}
}

func (c *Cluster) attemptVoteAndBroadcast(nextTerm, quorum int) {
	myNodeName := c.GetMyName()
	if !atomic.CompareAndSwapUint32(&c.state, follower, candidate) {
		return
	}

	if !c.voteNode(nextTerm, myNodeName) {
		c.logger.Info("[cluster] self-vote failed, term %d already voted for other", nextTerm)
		return
	}

	votesCount := 1
	messages := c.askVoteFromNodes(500*time.Millisecond, myNodeName, nextTerm)
	for _, message := range messages {
		if message.Success && message.VoteNodeName == myNodeName {
			votesCount++
		}
	}
	c.logger.Info("[cluster] term %d self-vote finished, received %d votes", nextTerm, votesCount)

	if votesCount < quorum {
		return
	}

	ackMessages := c.broadcastLeaderToNodes(1000*time.Millisecond, myNodeName, nextTerm, c.curNode.name)
	successCount := 1
	for _, message := range ackMessages {
		if message.Success {
			successCount++
		}
	}

	if successCount >= quorum && c.signLeader(c.curNode, nextTerm) {
		c.logger.Info("[cluster] node %s became leader (broadcast ack %d/%d)", c.GetMyName(), successCount, c.GetAliveNodeCount())
		return
	}

	c.logger.Info("[cluster] broadcast leader failed (ack %d/%d, quorum %d), advancing to next term", successCount, len(ackMessages)+1, quorum)
}

func (c *Cluster) heartbeat(ctx context.Context, m *heartbeatStreamManager) {
	defer e.OnError("cluster heartbeat")

	leaderHeartbeatInterval := c.config.Timeout / 3
	const followerCheckInterval = 500 * time.Millisecond
	const maxConsecutiveFailures = 3

	ticker := time.NewTicker(followerCheckInterval)
	defer ticker.Stop()

	consecutiveFailures := 0

	for {
		select {
		case <-ctx.Done():
			m.stopAll()
			return
		case <-ticker.C:
			if c.IsLeader() {
				if ok, successCnt, leastCnt := c.sendLeaderHeartbeats(m); ok {
					consecutiveFailures = 0
				} else {
					consecutiveFailures++
					c.logger.Warn("[cluster] heartbeat insufficient: %d/%d, consecutive failures: %d", successCnt, leastCnt, consecutiveFailures)
					if consecutiveFailures >= maxConsecutiveFailures {
						c.logger.Info("[cluster] too many heartbeat failures, stepping down as leader: %s", c.GetMyName())
						c.releaseWithNodeName(c.GetMyName())
						consecutiveFailures = 0
					}
				}
				ticker.Reset(leaderHeartbeatInterval)
			} else if c.IsFollower() {
				m.stopAll()
				if !c.IsReady() || c.GetLeaderNode() == nil {
					c.logger.Info("[cluster] follower %s not ready, triggering election", c.GetMyName())
					go c.fighting()
				}
				ticker.Reset(followerCheckInterval)
			}

			c.triggerReconnect()
		}
	}
}

func (c *Cluster) sendLeaderHeartbeats(m *heartbeatStreamManager) (bool, int, int) {
	c.logger.Trace("[cluster] leader %s sending heartbeat", c.GetMyName())

	var heartbeatNodes []*Node
	c.aliveNodes.Range(func(key, value interface{}) bool {
		nodeName := key.(string)
		if nodeName == c.GetMyName() {
			return true
		}
		node := value.(*Node)
		if _, ok := m.streams.Load(nodeName); !ok {
			m.startStream(node)
		}
		heartbeatNodes = append(heartbeatNodes, node)
		return true
	})

	var success atomic.Int32
	var wg sync.WaitGroup
	term := int32(c.term.Load())
	for _, node := range heartbeatNodes {
		wg.Add(1)
		go func(node *Node) {
			defer wg.Done()
			if m.sendHeartbeat(node.name, term) {
				success.Add(1)
			}
		}(node)
	}
	wg.Wait()

	leastCnt := c.getQuorum() - 1
	total := len(heartbeatNodes)
	successCnt := int(success.Load())
	if total < leastCnt || successCnt < leastCnt {
		return false, successCnt, leastCnt
	}

	c.logger.Trace("[cluster] heartbeat ok: %d/%d responses", successCnt, total)
	return true, successCnt, leastCnt
}

func broadcastToNodes[T any](c *Cluster, timeout time.Duration, sendFn func(ctx context.Context, n *Node) (*T, bool)) []*T {
	var targets []*Node
	c.aliveNodes.Range(func(key, value interface{}) bool {
		node := value.(*Node)
		if node.name != c.GetMyName() {
			targets = append(targets, node)
		}
		return true
	})

	ch := make(chan *T, len(targets))
	for _, target := range targets {
		go func(n *Node) {
			ctx, cancel := context.WithTimeout(c.getCtx(), timeout)
			defer cancel()

			respMsg, ok := sendFn(ctx, n)
			if ok && respMsg != nil {
				ch <- respMsg
			}
		}(target)
	}

	msgResponseList := make([]*T, 0, len(targets))
	withTimeout, cancel := context.WithTimeout(c.getCtx(), timeout)
	defer cancel()

	for {
		select {
		case <-withTimeout.Done():
			return msgResponseList
		case m := <-ch:
			msgResponseList = append(msgResponseList, m)
			if len(msgResponseList) == len(targets) {
				return msgResponseList
			}
		}
	}
}

func (c *Cluster) askLeaderFromNodes(timeout time.Duration, nodeName string, term int) []*proto.AskLeaderResponse {
	return broadcastToNodes(c, timeout, func(ctx context.Context, n *Node) (*proto.AskLeaderResponse, bool) {
		resp, err := n.askLeader(ctx, &proto.AskLeaderRequest{
			NodeName: nodeName,
			Term:     int32(term),
		})
		if err != nil && !errors.Is(err, context.DeadlineExceeded) {
			c.logger.Warn("[cluster] AskLeader to %s failed: %v", n.address, err)
			return nil, false
		}
		return resp, true
	})
}

func (c *Cluster) askVoteFromNodes(timeout time.Duration, nodeName string, term int) []*proto.AskVoteResponse {
	return broadcastToNodes(c, timeout, func(ctx context.Context, n *Node) (*proto.AskVoteResponse, bool) {
		resp, err := n.askVote(ctx, &proto.AskVoteRequest{
			NodeName: nodeName,
			Term:     int32(term),
		})
		if err != nil && !errors.Is(err, context.DeadlineExceeded) {
			c.logger.Warn("[cluster] AskVote to %s failed: %v", n.address, err)
			return nil, false
		}
		return resp, true
	})
}

func (c *Cluster) broadcastLeaderToNodes(timeout time.Duration, nodeName string, term int, leaderNodeName string) []*proto.BroadcastLeaderResponse {
	return broadcastToNodes(c, timeout, func(ctx context.Context, n *Node) (*proto.BroadcastLeaderResponse, bool) {
		resp, err := n.broadcastLeader(ctx, &proto.BroadcastLeaderRequest{
			NodeName:       nodeName,
			Term:           int32(term),
			LeaderNodeName: leaderNodeName,
		})
		if err != nil && !errors.Is(err, context.DeadlineExceeded) {
			c.logger.Warn("[cluster] BroadcastLeader to %s failed: %v", n.address, err)
			return nil, false
		}
		return resp, true
	})
}

// clearLeaderLocked clears c.leaderNode while holding c.leaderLock and returns the event name to emit.
func (c *Cluster) clearLeaderLocked() string {
	if c.leaderNode == nil {
		return ""
	}
	evName := eventNameUnsignFollower
	if c.leaderNode.name == c.GetMyName() {
		evName = eventNameUnsignMaster
	}
	c.leaderNode = nil
	return evName
}

func (c *Cluster) signLeader(node *Node, term int) bool {
	type pendingEvent struct {
		name   string
		leader string
	}
	var eventsToSend []pendingEvent

	c.leaderLock.Lock()
	if node == nil || !c.advanceTermUnlessStale(int64(term)) {
		c.leaderLock.Unlock()
		return false
	}

	newState := follower
	if node.name == c.GetMyName() {
		newState = leader
	}
	if !c.setStateUnlessClosed(newState) {
		c.leaderLock.Unlock()
		return false
	}

	if evName := c.clearLeaderLocked(); evName != "" {
		eventsToSend = append(eventsToSend, pendingEvent{name: evName})
	}

	if newState == leader {
		eventsToSend = append(eventsToSend, pendingEvent{name: eventNameSignMaster, leader: node.name})
	} else {
		c.curNode.updateHeartbeat()
		eventsToSend = append(eventsToSend, pendingEvent{name: eventNameSignFollower, leader: node.name})
	}

	c.leaderNode = node
	c.leaderLock.Unlock()

	for _, ev := range eventsToSend {
		c.createEvent(ev.name, ev.leader)
	}
	return true
}

func (c *Cluster) releaseWithNodeName(name string) {
	c.leaderLock.Lock()
	if c.leaderNode == nil || c.leaderNode.name != name {
		c.leaderLock.Unlock()
		return
	}

	if !atomic.CompareAndSwapUint32(&c.state, leader, follower) {
		c.leaderLock.Unlock()
		return
	}

	evName := c.clearLeaderLocked()
	c.leaderLock.Unlock()

	if evName != "" {
		c.createEvent(evName, "")
	}
}

func (c *Cluster) releaseLeader() {
	c.leaderLock.Lock()
	c.setStateUnlessClosed(follower)
	evName := c.clearLeaderLocked()
	c.leaderLock.Unlock()

	if evName != "" {
		c.createEvent(evName, "")
	}
}

func (c *Cluster) clearLeaderOnClose() string {
	c.leaderLock.Lock()
	defer c.leaderLock.Unlock()
	return c.clearLeaderLocked()
}

// advanceTermUnlessStale atomically raises the term to term, or reports false if the current term is already higher.
func (c *Cluster) advanceTermUnlessStale(term int64) bool {
	for {
		cur := c.term.Load()
		if term < cur {
			return false
		}
		if term == cur || c.term.CompareAndSwap(cur, term) {
			return true
		}
	}
}

// advanceTerm raises the local term to term; it never lowers it.
func (c *Cluster) advanceTerm(term int64) {
	for {
		cur := c.term.Load()
		if term <= cur || c.term.CompareAndSwap(cur, term) {
			return
		}
	}
}

// getVoteNodeName returns the node voted for in the given term, recording nodeName if not yet voted.
func (c *Cluster) getVoteNodeName(term int, nodeName string) string {
	c.votesLock.Lock()
	defer c.votesLock.Unlock()

	if v, ok := c.votesMap[term]; ok {
		return v
	}
	c.votesMap[term] = nodeName
	return nodeName
}

func (c *Cluster) voteNode(term int, nodeName string) bool {
	c.votesLock.Lock()
	defer c.votesLock.Unlock()

	if voteForNodeName, ok := c.votesMap[term]; ok {
		return voteForNodeName == nodeName
	}
	c.votesMap[term] = nodeName
	return true
}
