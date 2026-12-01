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
	"fmt"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/caiflower/common-tools/global/env"
	"github.com/caiflower/common-tools/pkg/safego"
)

func (c *Cluster) loadNodes() {
	if c.config.Mode == modeRedis {
		c.allNode.Clear()
		c.logger.Info("[cluster] redis mode: nodes will be discovered from Redis dynamically")
		return
	}

	type member struct {
		name string
		node *Node
	}
	var members []member
	var addresses []string
	replicasDiscovery := &c.config.ReplicasDiscovery

	if c.enableReplicasDiscovery() {
		replicas := c.discoverReplicasFromDNS()
		if replicas <= 0 {
			replicas = env.GetReplicas()
		}
		c.currentReplicas.Store(replicas)

		c.logger.Info("[cluster] replicas discovery enabled, current replicas: %d", replicas)
		for i := 0; i < replicas; i++ {
			domain := strings.Replace(replicasDiscovery.DomainPatten, "{suf}", strconv.Itoa(i), 1)
			address := fmt.Sprintf("%s:%d", domain, replicasDiscovery.Port)
			members = append(members, member{domain, newNode(address, domain, c.config.Timeout.Seconds()/3)})
			addresses = append(addresses, address)
		}
	} else {
		for _, n := range c.config.Nodes {
			address := n.IP + ":" + strconv.Itoa(n.Port)
			node := newNode(address, n.Name, c.config.Timeout.Seconds()/3)
			members = append(members, member{n.Name, node})
			addresses = append(addresses, address)
			if n.Local {
				c.curNode = node
			}
		}
	}

	c.allNode.Clear()
	for _, m := range members {
		c.allNode.Store(m.name, m.node)
	}

	c.ensureCurrentNodeInMembership()

	if c.IsEnable() {
		c.logger.Info("[cluster] loadNodes success, nodes=%+v, addresses=%+v", c.GetAllNodeNames(), addresses)
	}
}

func (c *Cluster) ensureCurrentNodeInMembership() {
	if c.curNode == nil {
		return
	}
	if _, ok := c.allNode.Load(c.curNode.name); !ok {
		c.allNode.Store(c.curNode.name, c.curNode)
	}
}

func (c *Cluster) enableReplicasDiscovery() bool {
	return c.config.ReplicasDiscovery.DomainPatten != "" && c.config.ReplicasDiscovery.Port > 0 && env.Kubernetes
}

func (c *Cluster) findCurNode() error {
	if c.curNode != nil {
		return nil
	}

	switch c.config.Mode {
	case modeSingle:
		c.curNode = newNode("127.0.0.1:10000", "single", c.config.Timeout.Seconds()/3)
	case modeRedis:
		return c.resolveRedisLocalNode()
	default:
		c.resolveClusterLocalNode()
	}
	return nil
}

func (c *Cluster) resolveRedisLocalNode() error {
	ip := strings.TrimSpace(env.GetLocalHostIP())
	if net.ParseIP(ip) == nil {
		return fmt.Errorf("redis mode requires a valid LOCAL_HOST_IP, got %q", ip)
	}

	nodeName := env.GetLocalDNS()
	if nodeName == "" {
		nodeName = ip
	}

	port := c.config.RedisDiscovery.Port
	if port == 0 {
		port = 8081
	}

	address := net.JoinHostPort(ip, strconv.Itoa(port))
	node := newNode(address, nodeName, c.config.Timeout.Seconds()/3)
	c.allNode.Store(nodeName, node)
	c.curNode = node

	c.logger.Info("[cluster] redis mode: set current node, name=%s, address=%s", nodeName, address)
	return nil
}

func (c *Cluster) resolveClusterLocalNode() {
	dns := env.GetLocalDNS()
	ip := env.GetLocalHostIP()
	c.allNode.Range(func(key, value interface{}) bool {
		node := value.(*Node)
		if (dns != "" && strings.Contains(node.address, dns)) ||
			(ip != "" && strings.Contains(node.address, ip)) {
			c.curNode = node
			return false
		}
		return true
	})

	if c.curNode != nil {
		return
	}

	address := fmt.Sprintf("%s:%d", dns, c.config.ReplicasDiscovery.Port)
	node := newNode(address, dns, c.config.Timeout.Seconds()/3)
	c.allNode.Store(dns, node)
	c.curNode = node

	c.logger.Info("[cluster] set default localhost, address=%s", address)
}

func (c *Cluster) markNodeUnavailable(nodeName string) {
	if v, ok := c.aliveNodes.LoadAndDelete(nodeName); ok {
		node := v.(*Node)
		if nodeName != c.GetMyName() {
			node.close()
		}
		c.logger.Warn("[cluster] node %s marked as unavailable", nodeName)
	}
}

func (c *Cluster) triggerReconnect() {
	if c.IsClosed() {
		return
	}
	if !atomic.CompareAndSwapUint32(&c.reconnectPending, 0, 1) {
		return
	}
	safego.Go(func() {
		defer atomic.StoreUint32(&c.reconnectPending, 0)
		c.reconnect()
	})
}

type connectResult struct {
	nodeName string
	node     *Node
	client   *grpcNodeClient
	err      error
}

func (c *Cluster) collectReconnectTargets() []connectResult {
	var pending []connectResult
	c.allNode.Range(func(key, value interface{}) bool {
		nodeName := key.(string)
		if c.curNode.name == nodeName {
			return true
		}
		node := value.(*Node)
		if _, ex := c.aliveNodes.Load(nodeName); ex && node.getGrpcClient() != nil {
			return true
		}
		if node.getGrpcClient() != nil {
			node.close()
		}
		pending = append(pending, connectResult{nodeName: nodeName, node: node})
		return true
	})
	return pending
}

func (c *Cluster) drainConnectResults(resultCh <-chan connectResult) {
	drainCtx, drainCancel := context.WithTimeout(c.getCtx(), 10*time.Second)
	defer drainCancel()
	for {
		select {
		case r := <-resultCh:
			if r.client != nil {
				_ = r.client.Close()
			}
		case <-drainCtx.Done():
			return
		}
	}
}

func (c *Cluster) reconnect() {
	c.connectLock.Lock()
	defer c.connectLock.Unlock()

	pending := c.collectReconnectTargets()
	if len(pending) == 0 {
		return
	}

	ctx, cancel := context.WithTimeout(c.getCtx(), 5*time.Second)
	defer cancel()

	resultCh := make(chan connectResult, len(pending))
	for i := range pending {
		go func(r connectResult) {
			client, err := newGrpcNodeClient(ctx, r.node.address, &c.config.TLS, c.config.TraceIDKey, c.clientUnaryInterceptors, c.clientStreamInterceptors)
			resultCh <- connectResult{nodeName: r.nodeName, node: r.node, client: client, err: err}
		}(pending[i])
	}

	for range len(pending) {
		select {
		case r := <-resultCh:
			if r.err != nil {
				c.logger.Trace("[cluster] connect to %s failed: %v", r.node.address, r.err)
				c.aliveNodes.Delete(r.nodeName)
				continue
			}
			r.node.setGrpcClient(r.client)
			c.aliveNodes.Store(r.nodeName, r.node)
			c.logger.Trace("[cluster] %s connected, now alive", r.nodeName)
		case <-ctx.Done():
			c.logger.Trace("[cluster] reconnect timeout, draining pending connections")
			go c.drainConnectResults(resultCh)
			return
		}
	}

	c.updateMetrics(c.IsLeader())
}

// requestReloadNodes asynchronously reloads the membership, at most once every 5s.
func (c *Cluster) requestReloadNodes() {
	if c.IsClosed() || !c.enableReplicasDiscovery() {
		return
	}
	const minInterval = int64(5 * time.Second)
	now := time.Now().UnixNano()
	last := c.lastReloadRequest.Load()
	if now-last < minInterval || !c.lastReloadRequest.CompareAndSwap(last, now) {
		return
	}
	safego.Go(func() {
		if c.IsClosed() || !c.reloadLock.TryLock() {
			return
		}
		defer c.reloadLock.Unlock()
		c.logger.Info("[cluster] membership looks stale (unknown leader), reloading nodes")
		_, _ = c.doReloadNodes()
	})
}

func (c *Cluster) reloadAllNodes(_ interface{}) (interface{}, error) {
	c.reloadLock.Lock()
	defer c.reloadLock.Unlock()
	return c.doReloadNodes()
}

func (c *Cluster) doReloadNodes() (interface{}, error) {
	c.logger.Info("[cluster] reloading all nodes")
	c.loadNodes()
	c.reconnect()
	return nil, nil
}

// getHeadlessServiceDomain extracts the headless service domain from DomainPatten.
// Example: "algo-invoker-{suf}.algo-invoker-headless.pixon.svc.cluster.local"
// -> "algo-invoker-headless.pixon.svc.cluster.local".
func (c *Cluster) getHeadlessServiceDomain() string {
	pattern := c.config.ReplicasDiscovery.DomainPatten
	const placeholder = "{suf}."
	idx := strings.Index(pattern, placeholder)
	if idx < 0 {
		return ""
	}
	return pattern[idx+len(placeholder):]
}

// discoverReplicasFromDNS queries the headless service DNS to get the ready replica count.
func (c *Cluster) discoverReplicasFromDNS() int {
	domain := c.getHeadlessServiceDomain()
	c.logger.Debug("[cluster] discovering replicas from DNS, domain=%s", domain)
	if domain == "" {
		return 0
	}

	addrs, err := net.LookupHost(domain)
	if err != nil {
		c.logger.Error("[cluster] DNS lookup for headless service %s failed: %v", domain, err)
		if v := c.currentReplicas.Load(); v != nil {
			return v.(int)
		}
		return 0
	}

	hostsLen := countClusterHostsEntries()
	sortedAddrs := append([]string(nil), addrs...)
	sort.Strings(sortedAddrs)
	replicas := max(len(addrs), hostsLen)
	c.logger.Info("[cluster] DNS discovery result: domain=%s, addrs=%v (count=%d), hostsEntries=%d, replicas=%d, currentReplicas=%v",
		domain, sortedAddrs, len(addrs), hostsLen, replicas, c.currentReplicas.Load())

	return replicas
}

func countClusterHostsEntries() int {
	data, err := os.ReadFile("/etc/hosts")
	if err != nil {
		return 0
	}
	cnt := 0
	for _, line := range strings.Split(string(data), "\n") {
		if strings.Contains(line, "cluster.local") {
			cnt++
		}
	}
	return cnt
}

// watchReplicas polls headless service DNS in the background to react to HPA scaling.
func (c *Cluster) watchReplicas(ctx context.Context) {
	interval := c.config.ReplicasDiscovery.PollInterval
	if interval <= 0 {
		interval = 30 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	// loadNodes owns currentReplicas; only seed it here if it is unset.
	if c.currentReplicas.Load() == nil {
		c.currentReplicas.Store(c.discoverReplicasFromDNS())
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			replicas := c.discoverReplicasFromDNS()
			currentReplicas, _ := c.currentReplicas.Load().(int)

			if replicas <= 0 || replicas == currentReplicas {
				c.logger.Debug("[cluster] current replicas=%d, no change", replicas)
				continue
			}

			c.logger.Info("[cluster] replicas changed: %d -> %d, reloading nodes", currentReplicas, replicas)
			c.currentReplicas.Store(replicas)
			_, _ = c.reloadAllNodes(nil)
		}
	}
}
