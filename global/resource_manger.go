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

package global

import (
	"os"
	"os/signal"
	"sort"
	"sync"
	"syscall"

	"github.com/caiflower/common-tools/pkg/logger"
)

// DefaultResourceManger
// 用于守护进程的优雅退出，如HTTP Server、database、cluster

type Resource interface {
	Close()
}

// OrderHTTPServer is the recommended close order for HTTP servers. It is the
// smallest order, so an HTTP server is closed first and stops accepting new
// requests before downstream resources (kafka/redis/db) are closed.
const OrderHTTPServer = 0

// OrderOTel is the close order for OpenTelemetry clients so the TracerProvider
// shuts down after servers, workers, Kafka, DB, and Redis finish flushing spans.
const OrderOTel = 1200

// ResourceWithOrder is an optional interface that resources can implement to specify their close order.
// Lower order values mean the resource will be closed earlier.
// Resources implementing this interface will have their Order() method called to determine close priority.
// If not implemented, the resource will use the default order provided when adding to the manager.
type ResourceWithOrder interface {
	Resource
	Order() int
}

type DaemonResource interface {
	Resource
	Name() string
	Start() error
}

type packageResource struct {
	Resource
	DaemonResource
	order int
}

func (p *packageResource) Name() string {
	if p.DaemonResource != nil {
		return p.DaemonResource.Name()
	}
	return "packageResource"
}

func (p *packageResource) Close() {
	if p.DaemonResource != nil {
		p.DaemonResource.Close()
	} else {
		p.Resource.Close()
	}
}

func (p *packageResource) Start() error {
	if p.DaemonResource != nil {
		return p.DaemonResource.Start()
	}
	return nil
}

type resourceManger struct {
	lock                sync.Locker
	resources           []Resource
	daemons             []DaemonResource
	pagePackageResource []packageResource
	running             bool
}

var DefaultResourceManger = &resourceManger{lock: &sync.Mutex{}}

func (rm *resourceManger) Add(resource Resource) {
	rm.AddWithOrder(resource, 1)
}

// AddWithOrder adds a resource with a specific close order.
// Lower order values mean the resource will be closed earlier.
// Recommended order values:
//   - HTTP servers: OrderHTTPServer, i.e. 0 (close first, stop accepting new requests / draining)
//   - Kafka consumers: 100 (close next, to stop consuming)
//   - Kafka producers: 200
//   - Redis/DB clients: 1000 (close after consumers and servers)
//   - OTel/telemetry clients: OrderOTel, i.e. 1200 (close after Redis/DB, before logger)
//   - Logger: 1000000000 (close last)
//   - Default(Add): 1
func (rm *resourceManger) AddWithOrder(resource Resource, order int) {
	rm.lock.Lock()
	defer rm.lock.Unlock()

	for _, v := range rm.resources {
		if v == resource {
			return
		}
	}

	rm.resources = append(rm.resources, resource)
	rm.pagePackageResource = append(rm.pagePackageResource,
		packageResource{Resource: resource, order: closeOrder(resource, order)})
}

func (rm *resourceManger) AddDaemonWithOrder(daemon DaemonResource, order int) {
	rm.lock.Lock()
	defer rm.lock.Unlock()

	for _, v := range rm.daemons {
		if v == daemon {
			return
		}
	}

	rm.daemons = append(rm.daemons, daemon)
	rm.pagePackageResource = append(rm.pagePackageResource,
		packageResource{DaemonResource: daemon, order: closeOrder(daemon, order)})
}

// closeOrder returns the resource's own Order() when it implements
// ResourceWithOrder, otherwise it returns the provided default order.
func closeOrder(resource interface{}, order int) int {
	if rwo, ok := resource.(ResourceWithOrder); ok {
		return rwo.Order()
	}

	return order
}

func (rm *resourceManger) AddDaemon(daemon DaemonResource) {
	rm.AddDaemonWithOrder(daemon, 100000)
}

func (rm *resourceManger) Signal() {
	resources, started := rm.beginSignal()
	if !started {
		return
	}
	defer rm.finishSignal()

	for _, resource := range resources {
		if err := resource.Start(); err != nil {
			logger.Fatal("Signal failed. Start '%s' resource failed. Error: %s", resource.Name(), err.Error())
		}
	}

	sign := make(chan os.Signal, 1)
	signal.Notify(sign, syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT)
	defer signal.Stop(sign)
	s := <-sign
	logger.Info("Accept signal %s. The application is shutting down...", s)
	rm.destroy()
}

func (rm *resourceManger) beginSignal() ([]packageResource, bool) {
	rm.lock.Lock()
	defer rm.lock.Unlock()
	if rm.running {
		return nil, false
	}
	rm.running = true
	rm.sortByOrder()
	snapshot := make([]packageResource, len(rm.pagePackageResource))
	copy(snapshot, rm.pagePackageResource)
	return snapshot, true
}

func (rm *resourceManger) finishSignal() {
	rm.lock.Lock()
	defer rm.lock.Unlock()
	rm.running = false
}

// sortByOrder sorts resources by close order descending, so that iterating in
// reverse closes them from the smallest order to the largest order.
func (rm *resourceManger) sortByOrder() {
	sort.Slice(rm.pagePackageResource, func(i, j int) bool {
		return rm.pagePackageResource[i].order > rm.pagePackageResource[j].order
	})
}

func (rm *resourceManger) destroy() {
	rm.lock.Lock()
	rm.sortByOrder()
	snapshot := make([]packageResource, len(rm.pagePackageResource))
	copy(snapshot, rm.pagePackageResource)
	rm.lock.Unlock()

	for i := len(snapshot) - 1; i >= 0; i-- {
		snapshot[i].Close()
	}
}
