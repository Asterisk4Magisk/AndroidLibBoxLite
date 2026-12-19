// Copyright 2026, AsteriskBOX contributors
// SPDX-License-Identifier: GPL-3.0
//
// URL test with options — full parity with husi's custom URL test.
//
// Injected by Asterisk4Magisk/AndroidLibBoxLite. Adapted from husi
// libcore/urltest/urltest.go (GPL-3.0, https://github.com/xchacha20-poly1305/husi).
// Rewritten to run inside the reF1nd/sing-box daemon package so the custom
// measurement can reach the instance's private outboundManager and
// urlTestHistoryStorage.
//
// Options reach this package over the stock StartedService.URLTest gRPC
// method as protobuf unknown fields (see AppendURLTestOptions), so the
// generated protobuf and reF1nd/sing-box itself stay untouched. The
// prepare_sources.py patch bridges the stock handler to handleURLTestOptions;
// a stock unpatched daemon ignores the unknown fields and still answers the
// plain URLTest.

package daemon

import (
	"context"
	"math"
	"time"

	"github.com/sagernet/sing-box/adapter"
	boxurltest "github.com/sagernet/sing-box/common/urltest"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/protocol/group"
	N "github.com/sagernet/sing/common/network"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
)

// URLTestFlags is the option bitmask for URLTestWithOptions. Mirrors husi's
// urltest.Flags (libcore/urltest/urltest.go:37-42).
type URLTestFlags uint8

const (
	// URLTestUnifiedDelay counts the latency from the request rather than
	// from the connection, which hides the cost of a handshake the proxy
	// would have paid anyway.
	URLTestUnifiedDelay URLTestFlags = 1 << iota
	// URLTestIgnoreHandshakeTime reports the response time alone, leaving
	// the handshake out entirely.
	URLTestIgnoreHandshakeTime
)

// urlTestUpdateGroups lets every urltest group that (transitively) contains
// realTag re-select against the fresh history. Mirrors the clash API delay
// endpoint (experimental/clashapi/proxies.go).
func urlTestUpdateGroups(outboundManager adapter.OutboundManager, realTag string) {
	if outboundManager == nil {
		return
	}
	for _, detour := range outboundManager.Outbounds() {
		urlTestGroup, isURLTestGroup := detour.(adapter.URLTestGroup)
		if !isURLTestGroup {
			continue
		}
		if !urlTestGroupContains(outboundManager, urlTestGroup, realTag, map[string]bool{detour.Tag(): true}) {
			continue
		}
		urlTestGroup.PerformUpdateCheck()
	}
}

func urlTestGroupContains(outboundManager adapter.OutboundManager, outboundGroup adapter.OutboundGroup, tag string, visited map[string]bool) bool {
	for _, member := range outboundGroup.All() {
		if member == tag {
			return true
		}
		if visited[member] {
			continue
		}
		detour, loaded := outboundManager.Outbound(member)
		if !loaded {
			continue
		}
		nestedGroup, isGroup := detour.(adapter.OutboundGroup)
		if !isGroup {
			continue
		}
		visited[member] = true
		if urlTestGroupContains(outboundManager, nestedGroup, tag, visited) {
			return true
		}
	}
	return false
}

// Wire format: the URL test options travel to the daemon as protobuf
// unknown fields on the stock StartedService.URLTest request, so neither
// the generated protobuf nor reF1nd/sing-box is modified. gRPC-go's
// default codec preserves unknown fields end to end (field 1 stays the
// outbound tag):
//
//	1000 (bytes)  — test link
//	1001 (varint) — timeout in milliseconds
//	1002 (varint) — URLTestFlags bitmask
//
// A stock, unpatched daemon ignores the unknown fields and performs the
// plain URLTest; a stock client cannot produce them.
const (
	urlTestOptionFieldLink    protowire.Number = 1000
	urlTestOptionFieldTimeout protowire.Number = 1001
	urlTestOptionFieldFlags   protowire.Number = 1002
)

// urlTestOptionsRequest is the decoded form of the unknown-field payload.
type urlTestOptionsRequest struct {
	Link      string
	TimeoutMs int32
	Flags     URLTestFlags
}

// AppendURLTestOptions attaches the options to request as unknown fields.
// The request must be freshly built by the caller: SetUnknown replaces any
// previously attached payload.
func AppendURLTestOptions(request *URLTestRequest, link string, timeoutMs int32, flags URLTestFlags) {
	var unknown []byte
	if link != "" {
		unknown = protowire.AppendTag(unknown, urlTestOptionFieldLink, protowire.BytesType)
		unknown = protowire.AppendString(unknown, link)
	}
	if timeoutMs > 0 {
		unknown = protowire.AppendTag(unknown, urlTestOptionFieldTimeout, protowire.VarintType)
		unknown = protowire.AppendVarint(unknown, uint64(timeoutMs))
	}
	unknown = protowire.AppendTag(unknown, urlTestOptionFieldFlags, protowire.VarintType)
	unknown = protowire.AppendVarint(unknown, uint64(flags))
	request.ProtoReflect().SetUnknown(unknown)
}

// urlTestOptionsFromRequest reports whether request carries the options
// envelope and returns its decoded form. A request without unknown fields,
// or with unknown fields outside this package's field numbers, is a stock
// URL test and returns loaded == false.
func urlTestOptionsFromRequest(request *URLTestRequest) (urlTestOptionsRequest, bool) {
	unknown := request.ProtoReflect().GetUnknown()
	var options urlTestOptionsRequest
	var loaded bool
	for len(unknown) > 0 {
		number, wireType, tagLength := protowire.ConsumeTag(unknown)
		if tagLength < 0 {
			return urlTestOptionsRequest{}, false
		}
		unknown = unknown[tagLength:]
		var valueLength int
		switch number {
		case urlTestOptionFieldLink:
			if wireType != protowire.BytesType {
				return urlTestOptionsRequest{}, false
			}
			options.Link, valueLength = protowire.ConsumeString(unknown)
			loaded = true
		case urlTestOptionFieldTimeout:
			if wireType != protowire.VarintType {
				return urlTestOptionsRequest{}, false
			}
			value, n := protowire.ConsumeVarint(unknown)
			if n < 0 {
				return urlTestOptionsRequest{}, false
			}
			options.TimeoutMs = int32(min(value, math.MaxInt32))
			loaded = true
			valueLength = n
		case urlTestOptionFieldFlags:
			if wireType != protowire.VarintType {
				return urlTestOptionsRequest{}, false
			}
			value, n := protowire.ConsumeVarint(unknown)
			if n < 0 {
				return urlTestOptionsRequest{}, false
			}
			options.Flags = URLTestFlags(uint8(value))
			loaded = true
			valueLength = n
		default:
			valueLength = protowire.ConsumeFieldValue(number, wireType, unknown)
		}
		if valueLength < 0 {
			return urlTestOptionsRequest{}, false
		}
		unknown = unknown[valueLength:]
	}
	return options, loaded
}

// handleURLTestOptions is the hook the prepare_sources.py patch calls from
// the stock StartedService.URLTest handler. It reports handled == false for
// a stock request, and for a urltest group target: such a group owns its
// link and selection, so it stays on the stock CheckOutbounds path.
//
// The measurement runs synchronously so a blocked gRPC handler throttles
// real measurements — that is what makes the caller's worker pool
// concurrency limit meaningful (husi awaits the same way).
func handleURLTestOptions(ctx context.Context, instance *Instance, request *URLTestRequest) (bool, error) {
	options, loaded := urlTestOptionsFromRequest(request)
	if !loaded {
		return false, nil
	}
	detour, err := resolveOutbound(instance, request.OutboundTag)
	if err != nil {
		return true, err
	}
	if _, isURLTestGroup := detour.(*group.URLTest); isURLTestGroup {
		return false, nil
	}
	// Use the instance already selected by StartedService.URLTest throughout
	// the call, including its on-demand endpoint, DNS and certificate context.
	timeout := time.Duration(options.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = C.TCPTimeout
	}
	testCtx, cancel := context.WithTimeout(instance.ctx, timeout)
	defer cancel()
	stop := context.AfterFunc(ctx, cancel)
	defer stop()
	testCtx = boxurltest.ContextWithUnifiedDelay(testCtx, options.Flags&URLTestUnifiedDelay != 0)
	latency, err := boxurltest.URLTestWithOptions(testCtx, options.Link, detour, &boxurltest.Options{
		IgnoreHandshakeTime: options.Flags&URLTestIgnoreHandshakeTime != 0,
	})
	if history := instance.urlTestHistoryStorage; history != nil && (err == nil || adapter.ShouldDeleteURLTestHistory(err)) {
		realTag := group.RealTag(detour, N.NetworkTCP)
		if err != nil {
			history.DeleteURLTestHistory(realTag)
		} else {
			history.StoreURLTestHistory(realTag, &adapter.URLTestHistory{Time: time.Now(), Delay: latency})
		}
		urlTestUpdateGroups(instance.outboundManager, realTag)
	}
	if err != nil {
		return true, status.Error(codes.Internal, err.Error())
	}
	return true, nil
}
