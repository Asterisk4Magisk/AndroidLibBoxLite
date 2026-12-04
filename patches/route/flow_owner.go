// Copyright 2026, Asterisk4Magisk contributors
// SPDX-License-Identifier: LGPL-3.0

package route

import (
	"context"
	"sync"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/common/androidcli/flowmeta"
	"github.com/sagernet/sing-box/common/process"
	N "github.com/sagernet/sing/common/network"
)

// FlowProcessResolver prepares a newly authenticated owner for native routing rules.
func (r *Router) FlowProcessResolver(ctx context.Context, h flowmeta.Header, owner *adapter.ConnectionOwner) func() *adapter.ConnectionOwner {
	if !r.NeedFindProcess() {
		return nil
	}
	if r.network != nil {
		process.CompleteFlowOwner(owner, r.network.PackageManager())
	}
	if r.processSearcher == nil {
		return nil
	}
	return sync.OnceValue(func() *adapter.ConnectionOwner {
		if !r.isLocalSource(h.Source.Addr()) {
			return owner
		}
		network := N.NetworkTCP
		if h.UDP {
			network = N.NetworkUDP
		}
		full, err := r.findProcessInfoCachedMode(ctx, network, h.Source, h.Destination, process.LookupFull)
		if err != nil || full == nil || full.UserId != owner.UserId {
			return owner
		}
		resolved := *owner
		resolved.ProcessPaths = full.ProcessPaths
		return &resolved
	})
}
