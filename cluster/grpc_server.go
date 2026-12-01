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
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"os"
	"time"

	"github.com/caiflower/common-tools/cluster/proto"
	"github.com/caiflower/common-tools/pkg/tools"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/protobuf/types/known/anypb"
)

func (c *Cluster) RegisterGRPCService(sd *grpc.ServiceDesc, ss interface{}) error {
	if _, exists := c.registeredServices[sd.ServiceName]; exists {
		return fmt.Errorf("gRPC service '%s' is already registered", sd.ServiceName)
	}
	if c.grpcServer != nil {
		return fmt.Errorf("gRPC service '%s' cannot be registered after cluster has started, please register before Start()", sd.ServiceName)
	}

	c.registeredServices[sd.ServiceName] = registeredService{desc: sd, impl: ss}
	return nil
}

func (c *Cluster) listen() error {
	lis, err := net.Listen("tcp", c.curNode.address)
	if err != nil {
		return fmt.Errorf("listen on %s failed: %w", c.curNode.address, err)
	}

	serverOpts := []grpc.ServerOption{
		grpc.KeepaliveParams(keepalive.ServerParameters{
			Time:    30 * time.Second,
			Timeout: 5 * time.Second,
		}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
			MinTime:             15 * time.Second,
			PermitWithoutStream: true,
		}),
		grpc.ChainUnaryInterceptor(append([]grpc.UnaryServerInterceptor{traceIdUnaryServerInterceptor(c.config.TraceIDKey)}, c.serverUnaryInterceptors...)...),
		grpc.ChainStreamInterceptor(append([]grpc.StreamServerInterceptor{traceIdStreamServerInterceptor(c.config.TraceIDKey)}, c.serverStreamInterceptors...)...),
	}
	if c.config.TLS.Enabled {
		creds, err := loadTLSServerCredentials(&c.config.TLS)
		if err != nil {
			_ = lis.Close()
			return fmt.Errorf("load TLS server credentials failed: %w", err)
		}
		serverOpts = append(serverOpts, grpc.Creds(creds))
	}

	srv := grpc.NewServer(serverOpts...)
	c.grpcServer = srv
	proto.RegisterClusterServiceServer(srv, newClusterServiceServer(c))

	for _, svc := range c.registeredServices {
		srv.RegisterService(svc.desc, svc.impl)
	}

	go func() {
		if err := srv.Serve(lis); err != nil {
			c.logger.Error("[cluster] grpc server serve failed: %v", err)
		}
	}()

	return nil
}

type clusterServiceServer struct {
	proto.UnimplementedClusterServiceServer
	cluster *Cluster
}

func newClusterServiceServer(c *Cluster) *clusterServiceServer {
	return &clusterServiceServer{cluster: c}
}

func (s *clusterServiceServer) Ping(ctx context.Context, req *proto.PingRequest) (*proto.PingResponse, error) {
	return &proto.PingResponse{}, nil
}

func (s *clusterServiceServer) AskLeader(ctx context.Context, req *proto.AskLeaderRequest) (*proto.AskLeaderResponse, error) {
	c := s.cluster
	resp := &proto.AskLeaderResponse{
		NodeName: c.GetMyName(),
		Term:     req.Term,
		Success:  false,
	}

	if myTerm := int32(c.GetMyTerm()); req.Term <= myTerm {
		resp.Term = myTerm
		resp.Success = true
		if c.IsReady() {
			resp.LeaderNodeName = c.GetLeaderName()
		}
	}

	if _, ok := c.aliveNodes.Load(req.NodeName); !ok {
		c.triggerReconnect()
	}

	return resp, nil
}

func (s *clusterServiceServer) AskVote(ctx context.Context, req *proto.AskVoteRequest) (*proto.AskVoteResponse, error) {
	c := s.cluster
	resp := &proto.AskVoteResponse{
		NodeName:     c.GetMyName(),
		Term:         req.Term,
		VoteNodeName: c.getVoteNodeName(int(req.Term), req.NodeName),
		Success:      true,
	}

	if !c.IsReady() || req.Term > int32(c.GetMyTerm()) {
		c.releaseLeader()
		c.logger.Info("[cluster] received AskVote term=%d from %s, cluster ready=%v, released leader", req.Term, req.NodeName, c.IsReady())
	} else {
		resp.Success = false
	}
	c.advanceTerm(int64(req.Term))
	c.logger.Info("[cluster] AskVote term=%d from %s, voted for %s, success=%v", req.Term, req.NodeName, resp.VoteNodeName, resp.Success)

	return resp, nil
}

func (s *clusterServiceServer) BroadcastLeader(ctx context.Context, req *proto.BroadcastLeaderRequest) (*proto.BroadcastLeaderResponse, error) {
	c := s.cluster
	resp := &proto.BroadcastLeaderResponse{
		NodeName: c.GetMyName(),
		Term:     req.Term,
		Success:  false,
	}

	if c.GetMyTerm() > int(req.Term) {
		resp.Term = int32(c.GetMyTerm())
		c.logger.Trace("[cluster] BroadcastLeader from %s, success=%v", req.NodeName, resp.Success)
		return resp, nil
	}

	leaderNode, isAlive := c.findNode(req.LeaderNodeName)
	if leaderNode == nil {
		c.advanceTerm(int64(req.Term))
		c.requestReloadNodes()
	} else {
		if !isAlive && req.LeaderNodeName != c.GetMyName() {
			c.triggerReconnect()
		}
		if c.signLeader(leaderNode, int(req.Term)) {
			resp.Success = true
			resp.LeaderNodeName = req.LeaderNodeName
		} else {
			resp.Term = int32(c.GetMyTerm())
		}
	}

	c.logger.Trace("[cluster] BroadcastLeader from %s, success=%v", req.NodeName, resp.Success)
	return resp, nil
}

func (s *clusterServiceServer) Heartbeat(stream proto.ClusterService_HeartbeatServer) error {
	c := s.cluster
	for {
		select {
		case <-stream.Context().Done():
			return stream.Context().Err()
		default:
		}

		req, err := stream.Recv()
		if err != nil {
			return err
		}

		resp := &proto.HeartbeatResponse{
			NodeName:       c.GetMyName(),
			Term:           req.Term,
			LeaderNodeName: c.GetLeaderName(),
		}

		if c.GetMyTerm() > int(req.Term) {
			resp.Term = int32(c.GetMyTerm())
			resp.Success = false
		} else if c.GetLeaderName() != req.NodeName {
			resp.Success = false
			c.logger.Debug("[cluster] heartbeat from %s rejected, current leader is %s", req.NodeName, c.GetLeaderName())
		} else {
			resp.Success = true
			c.curNode.updateHeartbeat()
		}

		if err := stream.Send(resp); err != nil {
			return err
		}
	}
}

func (s *clusterServiceServer) RemoteCall(ctx context.Context, req *proto.RemoteCallRequest) (*proto.RemoteCallResponse, error) {
	c := s.cluster
	f := &FuncSpec{
		traceID:  req.TraceId,
		uuid:     req.Uuid,
		funcName: req.FuncName,
		sync:     req.Sync,
	}

	if req.Param != nil {
		param, err := anyToInterface(req.Param)
		if err != nil {
			c.logger.Warn("[cluster] unmarshal remote call param failed: %s", err.Error())
		} else {
			f.param = param
		}
	}

	c.logger.Trace("[cluster] %s executing remote func '%s'", c.GetMyName(), f.funcName)
	c.callLocalFunc(f)

	resp := &proto.RemoteCallResponse{
		TraceId:  f.traceID,
		Uuid:     f.uuid,
		FuncName: f.funcName,
	}

	if f.result != nil {
		anyResult, err := interfaceToAny(f.result)
		if err != nil {
			c.logger.Warn("[cluster] marshal remote call result failed: %s", err.Error())
		} else {
			resp.Result = anyResult
		}
	}

	if f.err != nil {
		resp.Err = f.err.Error()
	}

	return resp, nil
}

func anyToInterface(anyMsg *anypb.Any) (interface{}, error) {
	if anyMsg == nil {
		return nil, nil
	}
	var result interface{}
	if err := tools.Unmarshal(anyMsg.Value, &result); err != nil {
		return nil, fmt.Errorf("unmarshal any value: %w", err)
	}
	if s, ok := result.(string); ok {
		return s, nil
	}
	return result, nil
}

func interfaceToAny(data interface{}) (*anypb.Any, error) {
	bytes, err := tools.Marshal(data)
	if err != nil {
		return nil, fmt.Errorf("marshal data to bytes: %w", err)
	}
	// TypeUrl uses Go's %T format for informational purposes only.
	// anyToInterface does not rely on TypeUrl for deserialization,
	// so non-standard names (e.g. "string", "[]uint8") are acceptable
	// for internal cluster communication.
	typeName := fmt.Sprintf("%T", data)
	return &anypb.Any{
		TypeUrl: "type.googleapis.com/" + typeName,
		Value:   bytes,
	}, nil
}

func buildBaseTLSConfig(cfg *TLSConfig, role string) (*tls.Config, *x509.CertPool, error) {
	cert, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
	if err != nil {
		return nil, nil, fmt.Errorf("load %s cert=%s key=%s failed: %w", role, cfg.CertFile, cfg.KeyFile, err)
	}

	tlsCfg := &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	}

	if cfg.CAFile == "" {
		return tlsCfg, nil, nil
	}

	caData, err := os.ReadFile(cfg.CAFile)
	if err != nil {
		return nil, nil, fmt.Errorf("read CA cert %s failed: %w", cfg.CAFile, err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caData) {
		return nil, nil, fmt.Errorf("failed to append CA cert from %s", cfg.CAFile)
	}
	return tlsCfg, pool, nil
}

func loadTLSServerCredentials(cfg *TLSConfig) (credentials.TransportCredentials, error) {
	tlsCfg, pool, err := buildBaseTLSConfig(cfg, "server")
	if err != nil {
		return nil, err
	}
	if pool != nil {
		tlsCfg.ClientCAs = pool
		tlsCfg.ClientAuth = tls.RequireAndVerifyClientCert
	}
	return credentials.NewTLS(tlsCfg), nil
}
