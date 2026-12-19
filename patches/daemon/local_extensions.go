// Copyright 2026, AsteriskBOX contributors
// SPDX-License-Identifier: GPL-3.0

package daemon

import (
	"context"
	"net"

	"github.com/sagernet/sing-box/common/androidcli/proxyip"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

type localExtension struct {
	service        *StartedService
	tokenDirectory string
}

func RegisterLocalExtensions(server grpc.ServiceRegistrar, service *StartedService, tokenDirectory string) {
	local := localExtension{service: service, tokenDirectory: tokenDirectory}
	RegisterProxyIpProbeServiceServer(server, &proxyIpProbeServer{localExtension: local})
	RegisterDnsEventsServiceServer(server, &dnsEventsServer{localExtension: local})
}

func (s *localExtension) authenticate(ctx context.Context) error {
	remote, ok := peer.FromContext(ctx)
	if !ok || remote.Addr == nil {
		return status.Error(codes.PermissionDenied, "missing local peer")
	}
	_, unix := remote.Addr.(*net.UnixAddr)
	tokens := metadata.ValueFromIncomingContext(ctx, proxyip.TokenHeader)
	if !(unix || proxyip.Loopback(remote.Addr.String())) || len(tokens) != 1 || !proxyip.ValidToken(s.tokenDirectory, tokens[0]) {
		return status.Error(codes.PermissionDenied, "invalid probe credentials")
	}
	return nil
}

// Instance() can be non-nil while Start is still running. Reject requests
// during transitions without waiting for a different instance to start.
func (s *localExtension) runningInstance() (*Instance, error) {
	s.service.serviceAccess.RLock()
	instance := s.service.instance
	running := s.service.serviceStatus.Status == ServiceStatus_STARTED
	s.service.serviceAccess.RUnlock()
	if !running || instance == nil || instance.ctx.Err() != nil {
		return nil, status.Error(codes.FailedPrecondition, "service is not started")
	}
	return instance, nil
}
