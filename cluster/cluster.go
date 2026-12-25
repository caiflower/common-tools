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
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caiflower/common-tools/global"
	"github.com/caiflower/common-tools/pkg/bean"
	"github.com/caiflower/common-tools/pkg/logger"
	"github.com/caiflower/common-tools/pkg/syncx"
	"github.com/caiflower/common-tools/pkg/tools"
	redisv2 "github.com/caiflower/common-tools/redis/v2"
	"github.com/petermattis/goid"
	"google.golang.org/grpc"
)

type ICluster interface {
	Name() string                                                                 // 名称
	Start() error                                                                 // 启动
	Close()                                                                       // 关闭
	IsClose() bool                                                                // 集群是否关闭
	IsReady() bool                                                                // 集群是否就绪
	IsLeader() bool                                                               // 当前节点是否是领导人
	IsCandidate() bool                                                            // 当前节点是否是候选人
	IsFollower() bool                                                             // 当前节点是否是群众
	GetLeaderNode() *Node                                                         // 获取当前的主节点
	GetLeaderName() string                                                        // 获取leader名称
	GetMyNode() *Node                                                             // 获取当前本节点
	GetNodeByName(name string) *Node                                              // 根据名称获取节点
	GetMyAddress() string                                                         // 获取当前节点通信地址
	GetMyName() string                                                            // 获得当前本节点名称
	GetMyTerm() int                                                               // 获取当前本节点任期
	GetAllNodeNames() []string                                                    // 获取所有节点名称
	GetAllNodeCount() int                                                         // 获取所有节点的数量
	GetAliveNodeNames() []string                                                  // 获取所有活着的节点名称
	GetAliveNodeCount() int                                                       // 获取在线节点数量
	GetLostNodeNames() []string                                                   // 获取所有失联节点名称
	AddJobTracker(v JobTracker) error                                             // add scheduler
	RemoveJobTracker(v JobTracker)                                                // remove scheduler
	RegisterFunc(funcName string, fn func(data interface{}) (interface{}, error)) // registerFunc
	RegisterGRPCService(sd *grpc.ServiceDesc, ss interface{}) error               // registerGRPCService
	GetGRPCClient(nodeName string) (grpc.ClientConnInterface, error)              // getGRPCClient
	// Deprecated: Use cluster.CallFuncAs[T] instead to avoid deserialization failures with remote calls.
	CallFunc(fc *FuncSpec) (interface{}, error) // callFunc
}

const (
	_init uint32 = iota
	follower
	candidate
	leader
	closed

	modeCluster = "cluster"
	modeSingle  = "single"
	modeRedis   = "redis"

	remoteFuncNameOfReloadAllNodes = "cluster.ReloadAllNodes"
)

type Config struct {
	Mode       string        `yaml:"mode" default:"cluster" json:"mode"`
	Timeout    time.Duration `yaml:"timeout" default:"5s" json:"timeout"`
	Enable     string        `yaml:"enable" default:"true" json:"enable"`
	TraceIDKey string        `yaml:"traceIdKey" default:"X-Request-ID" json:"traceIdKey"`
	TLS        TLSConfig     `yaml:"tls" json:"tls"`
	Nodes      []*struct {
		Name  string
		IP    string
		Port  int
		Local bool
	} `yaml:"nodes" json:"nodes"`
	RedisDiscovery    RedisDiscovery    `yaml:"redisDiscovery" json:"redisDiscovery"`
	ReplicasDiscovery ReplicasDiscovery `yaml:"replicasDiscovery" json:"replicasDiscovery"`
}

type TLSConfig struct {
	Enabled  bool   `yaml:"enabled" json:"enabled"`
	CertFile string `yaml:"certFile" json:"certFile"`
	KeyFile  string `yaml:"keyFile" json:"keyFile"`
	CAFile   string `yaml:"caFile" json:"caFile"`
}

type RedisDiscovery struct {
	BeanName            string        `yaml:"beanName"`                          // 如果为空，则Ioc分配
	DataPath            string        `yaml:"dataPath"`                          // redis key 前缀
	Port                int           `yaml:"port" default:"8081"`               // 节点通信端口
	ElectionInterval    time.Duration `yaml:"electionInterval" default:"15s"`    // 多久进行一次选主/续约
	ElectionPeriod      time.Duration `yaml:"electionPeriod" default:"30s"`      // 选主/续约后有效租期时间
	SyncLeaderInterval  time.Duration `yaml:"syncLeaderInterval" default:"10s"`  // 多久同步一次leader
	NodeRegisterTTL     time.Duration `yaml:"nodeRegisterTTL" default:"60s"`     // 节点注册信息的过期时间
	NodeSyncInterval    time.Duration `yaml:"nodeSyncInterval" default:"30s"`    // 多久同步一次节点信息
	NodeHeartbeatPeriod time.Duration `yaml:"nodeHeartbeatPeriod" default:"20s"` // 节点心跳续约周期
}

type ReplicasDiscovery struct {
	DomainPatten string        `yaml:"domainPatten"`
	Port         int           `yaml:"port" default:"8081"`
	PollInterval time.Duration `yaml:"pollInterval" default:"30s"` // HPA 支持：轮询 headless service DNS 的间隔
}

type registeredService struct {
	desc *grpc.ServiceDesc
	impl interface{}
}

type Cluster struct {
	lock                     sync.Locker    // 启动关闭锁
	fightingState            uint32         // 选举状态锁（modeCluster使用）
	redisFightingState       uint32         // 选举状态锁（modeRedis使用）
	redisWatchDogState       uint32         // WatchDog状态锁（modeRedis使用）
	config                   *Config        // 配置文件
	curNode                  *Node          // 当前节点
	leaderNode               *Node          // 领导节点
	leaderLock               sync.RWMutex   // leader锁
	allNode                  *sync.Map      // 所有的节点
	aliveNodes               *sync.Map      // 所有存活的节点
	term                     atomic.Int64   // 当前任期
	lastReloadRequest        atomic.Int64   // last passive reload time (UnixNano)
	reloadLock               sync.Mutex     // serializes membership reloads
	state                    uint32         // 集群状态
	grpcServer               *grpc.Server   // gRPC 服务端
	logger                   logger.ILog    // 日志框架
	votesMap                 map[int]string // 投票map term->nodeName
	votesLock                sync.Locker    // 投票锁
	localFuncs               map[string]func(data interface{}) (interface{}, error)
	localFuncsLock           sync.RWMutex
	registeredServices       map[string]registeredService // 预注册的 gRPC 服务
	serverUnaryInterceptors  []grpc.UnaryServerInterceptor
	serverStreamInterceptors []grpc.StreamServerInterceptor
	clientUnaryInterceptors  []grpc.UnaryClientInterceptor
	clientStreamInterceptors []grpc.StreamClientInterceptor
	Redis                    redisv2.RedisClient `autowired:"" conditional_on_property:"default.cluster.mode=redis"` // redis
	redisScriptManager       *redisv2.ScriptManager
	ctx                      context.Context
	cancelFunc               context.CancelFunc
	ctxLock                  sync.RWMutex // guards ctx / cancelFunc
	events                   chan *event
	eventMu                  sync.RWMutex
	eventsClosed             bool
	jobTrackers              *sync.Map
	closeFinished            chan struct{}
	consumerGID              atomic.Int64
	currentReplicas          atomic.Value
	connectLock              sync.Mutex
	reconnectPending         uint32
	heartbeatStreams         atomic.Pointer[heartbeatStreamManager]
}

type ClusterOption func(*Cluster)

// WithLogger sets the logger used by the cluster.
func WithLogger(l logger.ILog) ClusterOption {
	return func(c *Cluster) {
		if l != nil {
			c.logger = l
		}
	}
}

// WithServerUnaryInterceptors appends user gRPC unary interceptors to the
// cluster server, after the built-in traceId interceptor.
func WithServerUnaryInterceptors(interceptors ...grpc.UnaryServerInterceptor) ClusterOption {
	return func(c *Cluster) {
		for _, interceptor := range interceptors {
			if interceptor != nil {
				c.serverUnaryInterceptors = append(c.serverUnaryInterceptors, interceptor)
			}
		}
	}
}

// WithServerStreamInterceptors appends user gRPC stream interceptors to the
// cluster server, after the built-in traceId interceptor.
func WithServerStreamInterceptors(interceptors ...grpc.StreamServerInterceptor) ClusterOption {
	return func(c *Cluster) {
		for _, interceptor := range interceptors {
			if interceptor != nil {
				c.serverStreamInterceptors = append(c.serverStreamInterceptors, interceptor)
			}
		}
	}
}

// WithClientUnaryInterceptors appends user gRPC unary interceptors to cluster
// node clients, after the built-in traceId interceptor.
func WithClientUnaryInterceptors(interceptors ...grpc.UnaryClientInterceptor) ClusterOption {
	return func(c *Cluster) {
		for _, interceptor := range interceptors {
			if interceptor != nil {
				c.clientUnaryInterceptors = append(c.clientUnaryInterceptors, interceptor)
			}
		}
	}
}

// WithClientStreamInterceptors appends user gRPC stream interceptors to
// cluster node clients, after the built-in traceId interceptor.
func WithClientStreamInterceptors(interceptors ...grpc.StreamClientInterceptor) ClusterOption {
	return func(c *Cluster) {
		for _, interceptor := range interceptors {
			if interceptor != nil {
				c.clientStreamInterceptors = append(c.clientStreamInterceptors, interceptor)
			}
		}
	}
}

func NewClusterWithArgs(config Config, options ...ClusterOption) (*Cluster, error) {
	_ = tools.DoTagFunc(&config, []tools.FnObj{{Fn: tools.SetDefaultValueIfNil}})

	switch config.Mode {
	case modeCluster, modeSingle, modeRedis:
	default:
		config.Mode = modeCluster
	}

	cluster := &Cluster{
		config:             &config,
		allNode:            &sync.Map{},
		aliveNodes:         &sync.Map{},
		state:              _init,
		logger:             logger.DefaultLogger(),
		lock:               &sync.Mutex{},
		votesMap:           make(map[int]string),
		votesLock:          syncx.NewSpinLock(),
		jobTrackers:        &sync.Map{},
		localFuncs:         make(map[string]func(data interface{}) (interface{}, error)),
		registeredServices: make(map[string]registeredService),
	}

	for _, option := range options {
		if option != nil {
			option(cluster)
		}
	}

	if !cluster.IsEnable() {
		return cluster, nil
	}

	cluster.loadNodes()
	if err := cluster.findCurNode(); err != nil {
		return nil, err
	}
	if cluster.curNode == nil {
		return nil, errors.New("can not find local node")
	}
	cluster.aliveNodes.Store(cluster.GetMyName(), cluster.GetMyNode())
	cluster.logger.Info("[cluster] local node address: %s", cluster.curNode.address)

	if config.Mode == modeRedis && config.RedisDiscovery.BeanName != "" {
		b := bean.GetBean(config.RedisDiscovery.BeanName)
		if b == nil {
			panic(fmt.Sprintf("[cluster] redis mode, can not find redis bean %s.", config.RedisDiscovery.BeanName))
		}
		cluster.Redis = b.(redisv2.RedisClient)
	}

	cluster.RegisterFunc(remoteFuncNameOfReloadAllNodes, cluster.reloadAllNodes)
	initMetrics()

	return cluster, nil
}

func NewCluster(config Config, options ...ClusterOption) (*Cluster, error) {
	return NewClusterWithArgs(config, options...)
}

func (c *Cluster) Name() string {
	return fmt.Sprintf("Cluster:%s", c.config.Mode)
}

func (c *Cluster) Start() error {
	c.lock.Lock()
	for prevClose := c.closeFinished; prevClose != nil && atomic.LoadUint32(&c.state) == closed; prevClose = c.closeFinished {
		select {
		case <-prevClose:
			c.closeFinished = nil
		default:
			c.lock.Unlock()
			<-prevClose
			c.lock.Lock()
		}
	}
	defer c.lock.Unlock()

	curState := atomic.LoadUint32(&c.state)
	if !c.IsEnable() || (curState > _init && curState != closed) {
		return nil
	}
	if c.GetMyNode() == nil {
		return errors.New("start cluster failed. can not find current node")
	}

	c.term.Store(0)
	atomic.StoreUint32(&c.state, follower)

	ctx, cancelFunc := context.WithCancel(context.Background())
	c.setLifecycle(ctx, cancelFunc)

	if c.config.Mode != modeSingle {
		if err := c.listen(); err != nil {
			c.logger.Error("[cluster] start failed: %v", err)
			cancelFunc()
			c.setLifecycle(nil, nil)
			atomic.StoreUint32(&c.state, _init)
			return fmt.Errorf("start cluster failed: %w", err)
		}
		c.reconnect()
	}

	if c.enableReplicasDiscovery() {
		_, _ = c.reloadAllNodes(nil)
		go c.watchReplicas(ctx)

		for _, v := range c.GetAliveNodeNames() {
			if v != c.GetMyName() {
				if _, err := CallFuncAs[any](c, NewFuncSpec(v, remoteFuncNameOfReloadAllNodes, nil, 2*time.Second).IgnoreNotReady()); err != nil {
					c.logger.Error("[cluster] call %s reload nodes failed: %s", v, err.Error())
				}
			}
		}
	}

	events := make(chan *event, 100)
	closeFinished := make(chan struct{})
	c.eventMu.Lock()
	c.events = events
	c.eventsClosed = false
	c.eventMu.Unlock()
	c.closeFinished = closeFinished

	switch c.config.Mode {
	case modeSingle:
		defer func() {
			c.signLeader(c.GetMyNode(), 0)
			c.createEvent(eventNameSignFollower, c.curNode.name)
		}()
	case modeRedis:
		c.redisClusterStartUp()
	default:
		hbManager := newHeartbeatStreamManager(c)
		c.heartbeatStreams.Store(hbManager)
		go c.fighting()
		go c.heartbeat(ctx, hbManager)
	}

	go c.consumeEvent(events, closeFinished)
	c.createEvent(eventNameStartUp, "")
	c.logger.Info("[cluster] startup success")

	return nil
}

// setLifecycle sets the ctx and cancelFunc of the current run.
func (c *Cluster) setLifecycle(ctx context.Context, cancel context.CancelFunc) {
	c.ctxLock.Lock()
	c.ctx = ctx
	c.cancelFunc = cancel
	c.ctxLock.Unlock()
}

// getCtx returns the current run's ctx, or context.Background() if not started.
func (c *Cluster) getCtx() context.Context {
	c.ctxLock.RLock()
	ctx := c.ctx
	c.ctxLock.RUnlock()
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// setStateUnlessClosed moves the state to s unless the cluster is closed.
func (c *Cluster) setStateUnlessClosed(s uint32) bool {
	for {
		cur := atomic.LoadUint32(&c.state)
		if cur == closed {
			return false
		}
		if atomic.CompareAndSwapUint32(&c.state, cur, s) {
			return true
		}
	}
}

func (c *Cluster) Close() {
	if !c.IsEnable() {
		return
	}

	var (
		closeFinished chan struct{}
		hasConsumer   bool
		closedByMe    bool
	)
	func() {
		c.lock.Lock()
		defer c.lock.Unlock()

		if c.IsClosed() {
			closeFinished = c.closeFinished
			return
		}
		closedByMe = true

		// Mark closed and cancel lifecycle context first so reentrant Close()
		// short-circuits and shutdown never blocks on c.events while holding c.lock.
		atomic.StoreUint32(&c.state, closed)

		c.ctxLock.RLock()
		cancel := c.cancelFunc
		c.ctxLock.RUnlock()
		if cancel != nil {
			cancel()
		}

		// Clear leader state without writing to c.events; consumeEvent dispatches
		// final unsign callbacks from its tracked dispatched roles after draining.
		c.clearLeaderOnClose()
		c.curNode.clean()

		if m := c.heartbeatStreams.Load(); m != nil {
			m.stopAll()
		}

		c.aliveNodes.Range(func(key, value interface{}) bool {
			node := value.(*Node)
			if node.name != c.GetMyName() {
				node.close()
			}
			return true
		})

		if c.grpcServer != nil {
			c.grpcServer.Stop()
		}

		c.eventMu.Lock()
		if c.events != nil && !c.eventsClosed {
			c.eventsClosed = true
			close(c.events)
			hasConsumer = true
			closeFinished = c.closeFinished
		}
		c.eventMu.Unlock()

		if !hasConsumer {
			closeFinished = make(chan struct{})
			c.closeFinished = closeFinished
		}
	}()

	if closedByMe && !hasConsumer {
		defer close(closeFinished)
		c.finishClose()
		return
	}

	// Do not wait on closeFinished from inside consumeEvent itself; consumeEvent
	// finishes draining, dispatches final unsign callbacks, and closes closeFinished.
	if closeFinished != nil && goid.Get() != c.consumerGID.Load() {
		<-closeFinished
	}
}

func (c *Cluster) finishClose() {
	c.jobTrackers.Range(func(key, value interface{}) bool {
		if closer, ok := value.(global.Resource); ok {
			closer.Close()
		}
		return true
	})

	if c.logger != nil {
		c.logger.Info("[cluster] closed")
	}
}

func (c *Cluster) IsClosed() bool {
	return atomic.LoadUint32(&c.state) == closed
}

func (c *Cluster) IsClose() bool {
	return c.IsClosed()
}

func (c *Cluster) IsEnable() bool {
	enable, _ := strconv.ParseBool(c.config.Enable)
	return enable
}

func (c *Cluster) IsReady() bool {
	if c.config.Mode == modeRedis {
		return c.GetLeaderName() != ""
	}
	curState := atomic.LoadUint32(&c.state)
	return curState == leader || (curState == follower && c.isNodeHealthy(c.curNode))
}

func (c *Cluster) isNodeHealthy(node *Node) bool {
	if node == nil || node.isHeartbeatZero() {
		return false
	}
	if !node.isReady(c.config.Timeout) {
		return false
	}
	if node.getHealthScore() < 30 {
		return false
	}
	return node.getHeartbeatFailures() <= 3
}

func (c *Cluster) IsLeader() bool {
	return atomic.LoadUint32(&c.state) == leader
}

func (c *Cluster) IsCandidate() bool {
	return atomic.LoadUint32(&c.state) == candidate
}

func (c *Cluster) IsFollower() bool {
	return atomic.LoadUint32(&c.state) == follower
}

func (c *Cluster) GetLeaderNode() *Node {
	c.leaderLock.RLock()
	defer c.leaderLock.RUnlock()
	return c.leaderNode
}

func (c *Cluster) GetLeaderName() string {
	node := c.GetLeaderNode()
	if node == nil {
		return ""
	}
	return node.name
}

func (c *Cluster) GetMyNode() *Node {
	return c.curNode
}

func (c *Cluster) GetMyName() string {
	if c.curNode == nil {
		return ""
	}
	return c.curNode.name
}

func (c *Cluster) GetMyAddress() string {
	return c.curNode.address
}

func (c *Cluster) GetMyTerm() int {
	return int(c.term.Load())
}

func (c *Cluster) GetAllNodeNames() (allNames []string) {
	c.allNode.Range(func(key, value interface{}) bool {
		allNames = append(allNames, key.(string))
		return true
	})
	return
}

func (c *Cluster) GetAllNodeCount() int {
	return len(c.GetAllNodeNames())
}

func (c *Cluster) GetAliveNodeNames() (aliveNames []string) {
	c.aliveNodes.Range(func(key, value interface{}) bool {
		aliveNames = append(aliveNames, key.(string))
		return true
	})
	return
}

func (c *Cluster) GetAliveNodeCount() int {
	return len(c.GetAliveNodeNames())
}

func (c *Cluster) GetLostNodeNames() (lostNames []string) {
	c.allNode.Range(func(key, value interface{}) bool {
		if _, ok := c.aliveNodes.Load(key); !ok {
			lostNames = append(lostNames, key.(string))
		}
		return true
	})
	return
}

func (c *Cluster) GetNodeByName(name string) *Node {
	if v, ok := c.allNode.Load(name); ok {
		return v.(*Node)
	}
	return nil
}

// findNode looks up a node by name, preferring aliveNodes, then curNode, then allNode.
func (c *Cluster) findNode(name string) (node *Node, isAlive bool) {
	if v, ok := c.aliveNodes.Load(name); ok {
		return v.(*Node), true
	}
	if c.curNode != nil && c.curNode.name == name {
		return c.curNode, false
	}
	if v, ok := c.allNode.Load(name); ok {
		return v.(*Node), false
	}
	return nil, false
}

func (c *Cluster) AddJobTracker(v JobTracker) error {
	if v == nil {
		return errors.New("invalid job tracker")
	}
	c.jobTrackers.Store(v.Name(), v)
	return nil
}

func (c *Cluster) RemoveJobTracker(v JobTracker) {
	if v == nil {
		return
	}
	c.jobTrackers.Delete(v.Name())
}
