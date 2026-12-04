// Copyright 2026, Asterisk4Magisk contributors
// SPDX-License-Identifier: LGPL-3.0

package udpnat

import (
	"net/netip"
	"time"

	"github.com/sagernet/sing/common/buf"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/common/pipe"
)

// FlowKey identifies an authenticated bridge flow before routing.
type FlowKey struct {
	Source, Destination, Relay netip.AddrPort
	UID                        uint32
}

// NewPacket copies a borrowed payload before returning to the listener.
func (s *Service) NewPacket(key FlowKey, payload []byte) {
	s.deliverPacket(key, nil, payload)
}

// NewOwnedPacket takes ownership even when the flow is rejected.
func (s *Service) NewOwnedPacket(key FlowKey, buffer *buf.Buffer) {
	s.deliverPacket(key, buffer, nil)
}

func (s *Service) deliverPacket(key FlowKey, buffer *buf.Buffer, payload []byte) {
	conn, existing, ok := s.cache.GetAndRefreshOrAddLive(key, func() (*natConn, bool) {
		ok, ctx, writer, onClose := s.prepare(key)
		if !ok {
			return nil, false
		}
		source := M.SocksaddrFromNetIP(key.Source)
		conn := &natConn{
			cache:         s.cache,
			key:           key,
			expiryChanged: s.expiryChanged,
			writer:        writer,
			localAddr:     source,
			packetChan:    make(chan *N.PacketBuffer, 64),
			doneChan:      make(chan struct{}),
			readDeadline:  pipe.MakeDeadline(),
		}
		go s.handler.NewPacketConnectionEx(ctx, conn, source, M.SocksaddrFromNetIP(key.Destination), onClose)
		return conn, true
	})
	if !ok {
		buffer.Release()
		return
	}
	if !existing && s.expiryChanged != nil {
		s.expiryChanged()
	}
	options := conn.waitOptions()
	if buffer == nil {
		buffer = options.NewBufferSize(len(payload))
		_, _ = buffer.Write(payload)
		options.PostReturn(buffer)
	} else {
		buffer = options.Copy(buffer)
	}
	conn.deliver(buffer, M.SocksaddrFromNetIP(key.Destination))
}

// SetExpiryChanged installs the timer notification before the listener starts.
func (s *Service) SetExpiryChanged(notify func()) { s.expiryChanged = notify }

func (s *Service) NextExpiration() time.Time { return s.cache.NextExpiration() }
