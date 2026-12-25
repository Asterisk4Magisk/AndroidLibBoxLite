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

// AssociationKey identifies the authenticated sender across UDP destinations.
type AssociationKey struct {
	Source, Relay netip.AddrPort
	UID           uint32
}

// NewPacket copies a borrowed payload before returning to the listener.
func (s *Service) NewPacket(key AssociationKey, destination netip.AddrPort, payload []byte) {
	s.deliverPacket(key, destination, nil, payload)
}

// NewOwnedPacket takes ownership even when the flow is rejected.
func (s *Service) NewOwnedPacket(key AssociationKey, destination netip.AddrPort, buffer *buf.Buffer) {
	s.deliverPacket(key, destination, buffer, nil)
}

func (s *Service) deliverPacket(key AssociationKey, destination netip.AddrPort, buffer *buf.Buffer, payload []byte) {
	conn, existing, ok := s.cache.GetAndRefreshOrAddLive(key, func() (*natConn, bool) {
		ok, ctx, writer, onClose := s.prepare(key, destination)
		if !ok {
			return nil, false
		}
		source := M.SocksaddrFromNetIP(key.Source)
		conn := &natConn{
			service:      s,
			key:          key,
			writer:       writer,
			localAddr:    source,
			queueSignal:  make(chan struct{}, 1),
			doneChan:     make(chan struct{}),
			readDeadline: pipe.MakeDeadline(),
		}
		go s.handler.NewPacketConnectionEx(ctx, conn, source, M.SocksaddrFromNetIP(destination), onClose)
		return conn, true
	})
	if !ok {
		buffer.Release()
		return
	}
	if !existing && s.expiryChanged != nil {
		s.expiryChanged()
	}
	conn.deliver(buffer, payload, M.SocksaddrFromNetIP(destination))
}

func (c *natConn) deliver(buffer *buf.Buffer, payload []byte, destination M.Socksaddr) {
	c.handlerAccess.RLock()
	select {
	case <-c.doneChan:
		c.handlerAccess.RUnlock()
		buffer.Release()
		return
	default:
	}
	options := c.readWaitOptions
	if buffer == nil {
		buffer = options.NewBufferSize(len(payload))
		_, _ = buffer.Write(payload)
		options.PostReturn(buffer)
	} else {
		buffer = options.Copy(buffer)
	}
	handler := c.handler
	if handler == nil {
		c.enqueue(buffer, destination)
	}
	c.handlerAccess.RUnlock()
	if handler != nil {
		handler.NewPacketEx(buffer, destination)
	}
}

func (c *natConn) waitOptions() N.ReadWaitOptions {
	c.handlerAccess.RLock()
	defer c.handlerAccess.RUnlock()
	return c.readWaitOptions
}

func (c *natConn) refresh() {
	c.service.cache.RefreshLiveValue(c.key, c)
}

// SetExpiryChanged installs the timer notification before the listener starts.
func (s *Service) SetExpiryChanged(notify func()) { s.expiryChanged = notify }

func (s *Service) NextExpiration() time.Time { return s.cache.NextExpiration() }

func (s *Service) observeQueue(used int64) {
	for peak := s.queuePeak.Load(); used > peak; peak = s.queuePeak.Load() {
		if s.queuePeak.CompareAndSwap(peak, used) {
			break
		}
	}
}

func (s *Service) QueueStats() (peakBytes int64, drops uint64) {
	return s.queuePeak.Load(), s.queueDrops.Load()
}
