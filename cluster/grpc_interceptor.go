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

	golocalv1 "github.com/caiflower/common-tools/pkg/golocal/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

func bindIncomingTraceID(ctx context.Context, traceIdKey string) {
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		if values := md.Get(traceIdKey); len(values) > 0 {
			golocalv1.PutTraceID(values[0])
		}
	}
	golocalv1.PutContext(ctx)
}

func injectOutgoingTraceID(ctx context.Context, traceIdKey string) context.Context {
	traceId := golocalv1.GetTraceID()
	if traceId == "" {
		return ctx
	}
	md, ok := metadata.FromOutgoingContext(ctx)
	if !ok {
		md = metadata.Pairs(traceIdKey, traceId)
	} else {
		md = md.Copy()
		md.Set(traceIdKey, traceId)
	}
	return metadata.NewOutgoingContext(ctx, md)
}

func traceIdUnaryServerInterceptor(traceIdKey string) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req interface{}, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (interface{}, error) {
		bindIncomingTraceID(ctx, traceIdKey)
		defer golocalv1.Clean()
		return handler(ctx, req)
	}
}

func traceIdStreamServerInterceptor(traceIdKey string) grpc.StreamServerInterceptor {
	return func(srv interface{}, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		bindIncomingTraceID(ss.Context(), traceIdKey)
		defer golocalv1.Clean()
		return handler(srv, ss)
	}
}

func traceIdUnaryClientInterceptor(traceIdKey string) grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply interface{}, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		ctx = injectOutgoingTraceID(ctx, traceIdKey)
		return invoker(ctx, method, req, reply, cc, opts...)
	}
}

func traceIdStreamClientInterceptor(traceIdKey string) grpc.StreamClientInterceptor {
	return func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
		ctx = injectOutgoingTraceID(ctx, traceIdKey)
		return streamer(ctx, desc, cc, method, opts...)
	}
}
