// Copyright 2026, Asterisk4Magisk contributors
// SPDX-License-Identifier: LGPL-3.0

package socks

import (
	"context"
	"net"
	"net/netip"
	"os"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/adapter/inbound"
	"github.com/sagernet/sing-box/common/androidcli/flowmeta"
	"github.com/sagernet/sing-box/common/androidcli/udpnat"
	"github.com/sagernet/sing-box/common/listener"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common/buf"
	sBufio "github.com/sagernet/sing/common/bufio"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

const maxUDPDatagram = 65535

type flowInbound struct {
	inbound.Adapter
	ctx       context.Context
	router    adapter.Router
	logger    log.ContextLogger
	listener  *listener.Listener
	nat       *udpnat.Service
	token     string
	natExpiry chan struct{}
}

func newFlowInbound(ctx context.Context, router adapter.Router, logger log.ContextLogger, tag string, options option.SocksInboundOptions, token string) (adapter.Inbound, error) {
	if len(token) != 32 {
		return nil, flowmeta.ErrHeader
	}
	i := &flowInbound{
		Adapter:   inbound.NewAdapter("socks", tag),
		ctx:       ctx,
		router:    router,
		logger:    logger,
		token:     token,
		natExpiry: make(chan struct{}, 1),
	}
	udpTimeout := time.Duration(options.UDPTimeout)
	if udpTimeout == 0 {
		udpTimeout = C.UDPTimeout
	}
	i.nat = udpnat.New(i, i.prepare, udpTimeout, false)
	i.nat.SetExpiryChanged(i.signalUDPExpiry)
	i.listener = listener.New(listener.Options{
		Context:           ctx,
		Logger:            logger,
		Network:           []string{"tcp", "udp"},
		Listen:            options.ListenOptions,
		ConnectionHandler: i,
		PacketHandler:     i,
	})
	return i, nil
}

func (i *flowInbound) Start(stage adapter.StartStage, scope *adapter.Scope) error {
	if stage != adapter.StartStateStart {
		return nil
	}
	if err := i.listener.Start(); err != nil {
		return err
	}
	scope.Add(func() error {
		err := i.listener.Close()
		i.listener.WaitUDPInput()
		if peak, drops := i.nat.QueueStats(); drops != 0 {
			i.logger.Warn("UDP bridge queue drops=", drops, " peak bytes=", peak)
		}
		i.nat.Purge()
		return err
	})
	go i.expireUDP(scope.Context())
	return nil
}

func (i *flowInbound) expireUDP(ctx context.Context) {
	var timer *time.Timer
	var wake <-chan time.Time
	var scheduled time.Time
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-i.natExpiry:
		case <-wake:
			wake = nil
			scheduled = time.Time{}
			i.nat.PurgeExpired()
		}
		next := i.nat.NextExpiration()
		if next.Equal(scheduled) {
			continue
		}
		scheduled = next
		if next.IsZero() {
			timer.Stop()
			wake = nil
		} else {
			if timer == nil {
				timer = time.NewTimer(time.Until(next))
			} else {
				timer.Reset(time.Until(next))
			}
			wake = timer.C
		}
	}
}

func (i *flowInbound) signalUDPExpiry() {
	select {
	case i.natExpiry <- struct{}{}:
	default:
	}
}

func (i *flowInbound) InterfaceUpdated(context.Context) {
	i.nat.Purge()
	i.signalUDPExpiry()
}

func (i *flowInbound) metadata(ctx context.Context, h flowmeta.Header) adapter.InboundContext {
	m := adapter.InboundContext{
		Inbound:           i.Tag(),
		InboundType:       i.Type(),
		Source:            M.SocksaddrFromNetIP(h.Source),
		Destination:       M.SocksaddrFromNetIP(h.Destination),
		OriginDestination: M.SocksaddrFromNetIP(h.Destination),
	}
	if h.UID != flowmeta.UnknownUID {
		m.ProcessInfo = &adapter.ConnectionOwner{UserId: int32(h.UID)}
		if r, ok := i.router.(interface {
			FlowProcessResolver(context.Context, flowmeta.Header, *adapter.ConnectionOwner) func() *adapter.ConnectionOwner
		}); ok {
			m.ProcessInfoResolver = r.FlowProcessResolver(ctx, h, m.ProcessInfo)
		}
	}
	return m
}

func (i *flowInbound) NewConnection(ctx context.Context, conn net.Conn, _ adapter.InboundContext, onClose N.CloseHandlerFunc) {
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	h, err := flowmeta.Read(conn, i.token)
	if err != nil {
		N.CloseOnHandshakeFailure(conn, onClose, err)
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	if h.UID == 0 || h.UID == flowmeta.UnknownUID {
		ctx = flowmeta.ContextWithHeader(ctx, h)
	}
	i.router.RouteConnectionEx(ctx, conn, i.metadata(ctx, h), onClose)
}

func (i *flowInbound) NewPacket(buffer *buf.Buffer, source M.Socksaddr) {
	i.newPacket(buffer, source, false)
}

func (*flowInbound) PacketBufferSize() int { return maxUDPDatagram }

func (i *flowInbound) newPacket(buffer *buf.Buffer, source M.Socksaddr, owned bool) {
	header, headerSize, err := flowmeta.Parse(buffer.Bytes(), i.token, true)
	if err != nil {
		if owned {
			buffer.Release()
		}
		return
	}
	key := udpnat.AssociationKey{Source: header.Source, Relay: source.AddrPort(), UID: header.UID}
	// For small payloads, size the queued buffer to the datagram instead of
	// transferring the full-size listener receive buffer.
	if owned && buffer.Len() > buffer.Cap()/2 {
		buffer.Advance(headerSize)
		i.nat.NewOwnedPacket(key, header.Destination, buffer)
		return
	}
	i.nat.NewPacket(key, header.Destination, buffer.Bytes()[headerSize:])
	if owned {
		buffer.Release()
	}
}

func (i *flowInbound) NewPacketBatch(buffers []*buf.Buffer, sources []M.Socksaddr) {
	if len(buffers) != len(sources) {
		buf.ReleaseMulti(buffers)
		return
	}
	for index, buffer := range buffers {
		i.newPacket(buffer, sources[index], true)
	}
}

func (i *flowInbound) prepare(key udpnat.AssociationKey, destination netip.AddrPort) (bool, context.Context, N.PacketWriter, N.CloseHandlerFunc) {
	header := flowmeta.Header{Source: key.Source, Destination: destination, UDP: true, UID: key.UID}
	ctx := flowmeta.ContextWithHeader(log.ContextWithNewID(i.ctx), header)
	return true, ctx, &flowPacketWriter{inbound: i, header: header, relay: M.SocksaddrFromNetIP(key.Relay)}, nil
}

func (i *flowInbound) NewPacketConnectionEx(ctx context.Context, conn N.PacketConn, source, destination M.Socksaddr, onClose N.CloseHandlerFunc) {
	h, _ := flowmeta.HeaderFromContext(ctx)
	i.router.RoutePacketConnectionEx(ctx, conn, i.metadata(ctx, h), onClose)
}

type flowPacketWriter struct {
	inbound *flowInbound
	header  flowmeta.Header
	relay   M.Socksaddr
}

func (w *flowPacketWriter) FrontHeadroom() int { return flowmeta.MaxHeader }

func (w *flowPacketWriter) WriterMTU() int { return maxUDPDatagram }

func (w *flowPacketWriter) WritePacket(buffer *buf.Buffer, source M.Socksaddr) error {
	packet, err := w.wrapPacket(buffer, source)
	if packet == nil {
		return err
	}
	return w.inbound.listener.PacketWriter().WritePacket(packet, w.relay)
}

func (w *flowPacketWriter) WritePacketBatch(buffers []*buf.Buffer, sources []M.Socksaddr) error {
	if len(buffers) != len(sources) {
		buf.ReleaseMulti(buffers)
		return os.ErrInvalid
	}
	// The batch writer takes ownership. Compact valid frames in place.
	count := 0
	for index, buffer := range buffers {
		packet, err := w.wrapPacket(buffer, sources[index])
		if err != nil {
			buf.ReleaseMulti(buffers[:count])
			buf.ReleaseMulti(buffers[index+1:])
			return err
		}
		if packet != nil {
			buffers[count], sources[count] = packet, w.relay
			count++
		}
	}
	if count == 0 {
		return nil
	}
	writer := sBufio.NewPacketBatchWriter(w.inbound.listener.PacketWriter())
	return writer.WritePacketBatch(buffers[:count], sources[:count])
}

// wrapPacket consumes buffer, releasing rejected datagrams immediately.
func (w *flowPacketWriter) wrapPacket(buffer *buf.Buffer, source M.Socksaddr) (*buf.Buffer, error) {
	if !source.IsIP() || source.Addr.Unmap().Is6() != w.header.Source.Addr().Unmap().Is6() {
		buffer.Release()
		return nil, nil
	}
	var header [flowmeta.MaxHeader]byte
	n, err := w.header.Reverse(source.AddrPort()).MarshalTo(header[:], w.inbound.token)
	if err != nil {
		buffer.Release()
		return nil, err
	}
	// The outer UDP datagram includes the flow header and uses the relay's IP family.
	maxFrame := 65527 // IPv6 payload length minus the UDP header.
	if w.relay.Addr.Unmap().Is4() {
		maxFrame = 65507 // IPv4 total length also includes the IP header.
	}
	if n+buffer.Len() > maxFrame {
		buffer.Release()
		return nil, nil
	}
	if buffer.Start() >= n {
		copy(buffer.ExtendHeader(n), header[:n])
		return buffer, nil
	}
	output := buf.NewSize(n + buffer.Len())
	_, _ = output.Write(header[:n])
	_, _ = output.Write(buffer.Bytes())
	buffer.Release()
	return output, nil
}
