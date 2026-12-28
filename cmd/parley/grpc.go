package main

import (
	"crypto/tls"
	"errors"
	"net"

	"github.com/luminyra/parley/internal/meeting"
	platform "github.com/luminyra/trans/rpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

// An empty address leaves existing HTTP-only deployments unchanged. A TLS
// terminator can use a literal loopback address as its plaintext upstream.
func backendListener(s meeting.Service, addr, cert, key string) (*grpc.Server, net.Listener, error) {
	if addr == "" && cert == "" && key == "" {
		return nil, nil, nil
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, nil, errors.New("expected PARLEY_GRPC_LISTEN=host:port")
	}
	opts := append((platform.Options{}).ServerOptions(), grpc.MaxRecvMsgSize(8192), grpc.MaxHeaderListSize(16384))
	if cert != "" || key != "" {
		pair, err := tls.LoadX509KeyPair(cert, key)
		if err != nil {
			return nil, nil, errors.New("cannot load Parley gRPC TLS certificate and key")
		}
		opts = append(opts, grpc.Creds(credentials.NewTLS(&tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12})))
	} else if !net.ParseIP(host).IsLoopback() {
		return nil, nil, errors.New("non-loopback gRPC requires PARLEY_GRPC_TLS_CERT and PARLEY_GRPC_TLS_KEY")
	}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, err
	}
	rpc := grpc.NewServer(opts...)
	s.RegisterBackend(rpc)
	return rpc, l, nil
}
