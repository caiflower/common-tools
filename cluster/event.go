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
	"fmt"
	"runtime/debug"
	"sync/atomic"
	"time"

	"github.com/petermattis/goid"
)

const (
	eventNameStartUp        = "StartUp"
	eventNameSignMaster     = "SignMaster"
	eventNameSignFollower   = "SignFollower"
	eventNameUnsignMaster   = "UnsignMaster"
	eventNameUnsignFollower = "UnsignFollower"
	eventNameElectionStart  = "ElectionStart"
	eventNameElectionFinish = "ElectionFinish"
	eventNameClose          = "Close"
)

type event struct {
	name        string
	clusterStat uint32
	nodeName    string
	leaderName  string
}

func (c *Cluster) createEvent(name, leaderName string) {
	c.eventMu.RLock()
	defer c.eventMu.RUnlock()
	if c.eventsClosed || c.events == nil {
		return
	}
	if c.IsClosed() && name != eventNameClose {
		return
	}
	select {
	case c.events <- &event{name, atomic.LoadUint32(&c.state), c.GetMyName(), leaderName}:
	case <-c.getCtx().Done():
	}
}

func (c *Cluster) forEachJobTracker(fn func(JobTracker)) {
	c.jobTrackers.Range(func(key, value interface{}) bool {
		fn(value.(JobTracker))
		return true
	})
}

type dispatchedRoles struct {
	leading   bool
	following bool
}

func (c *Cluster) consumeEvent(events <-chan *event, closeFinished chan struct{}) {
	c.consumerGID.Store(goid.Get())
	defer func() {
		c.consumerGID.Store(0)
		close(closeFinished)
	}()

	var roles dispatchedRoles
	for ev := range events {
		c.dispatchEvent(ev, &roles)
	}

	if roles.leading {
		c.dispatchEvent(&event{
			name:        eventNameUnsignMaster,
			clusterStat: closed,
			nodeName:    c.GetMyName(),
		}, &roles)
	}
	if roles.following {
		c.dispatchEvent(&event{
			name:        eventNameUnsignFollower,
			clusterStat: closed,
			nodeName:    c.GetMyName(),
		}, &roles)
	}

	if c.logger != nil {
		c.logger.Debug("[cluster] %s closed, status=%s", c.GetMyName(), getStatusName(atomic.LoadUint32(&c.state)))
	}
	c.finishClose()
}

func (c *Cluster) dispatchEvent(ev *event, roles *dispatchedRoles) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Printf("%s [ERROR] - Got a runtime error %s. %s\n%s", time.Now().Format("2006-01-02 15:04:05"), "consumeEvent", r, string(debug.Stack()))
		}
	}()

	switch ev.name {
	case eventNameStartUp:
		c.logger.Debug("[cluster] %s started, status=%s", ev.nodeName, getStatusName(ev.clusterStat))
	case eventNameSignFollower:
		roles.following = true
		c.logger.Debug("[cluster] %s became follower, status=%s", ev.nodeName, getStatusName(ev.clusterStat))
		c.updateMetrics(false)
		c.forEachJobTracker(func(jt JobTracker) {
			jt.OnStartedFollowing(ev.leaderName)
		})
	case eventNameSignMaster:
		roles.leading = true
		c.logger.Debug("[cluster] %s became leader, status=%s", ev.nodeName, getStatusName(ev.clusterStat))
		c.updateMetrics(true)
		c.forEachJobTracker(func(jt JobTracker) {
			jt.OnStartedLeading()
		})
	case eventNameUnsignMaster:
		roles.leading = false
		c.logger.Debug("[cluster] %s stepped down as leader, status=%s", ev.nodeName, getStatusName(ev.clusterStat))
		c.updateMetrics(false)
		c.forEachJobTracker(func(jt JobTracker) {
			jt.OnStoppedLeading()
		})
	case eventNameElectionStart:
		c.logger.Debug("[cluster] %s election started, status=%s", ev.nodeName, getStatusName(ev.clusterStat))
	case eventNameElectionFinish:
		c.logger.Debug("[cluster] %s election finished, status=%s", ev.nodeName, getStatusName(ev.clusterStat))
	case eventNameUnsignFollower:
		roles.following = false
		c.logger.Debug("[cluster] %s lost leader, status=%s", ev.nodeName, getStatusName(ev.clusterStat))
		c.updateMetrics(false)
		c.forEachJobTracker(func(jt JobTracker) {
			jt.OnStoppedFollowing()
		})
	case eventNameClose:
		c.logger.Debug("[cluster] %s closed, status=%s", ev.nodeName, getStatusName(ev.clusterStat))
	default:
		c.logger.Warn("[cluster] unknown event type: %s", ev.name)
	}
}

func getStatusName(s uint32) string {
	switch s {
	case closed:
		return "closed"
	case _init:
		return "init"
	case candidate:
		return "candidate"
	case follower:
		return "follower"
	case leader:
		return "leader"
	default:
		return ""
	}
}
