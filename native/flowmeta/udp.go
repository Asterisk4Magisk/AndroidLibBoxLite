// Copyright 2026, Asterisk4Magisk contributors
// SPDX-License-Identifier: LGPL-3.0

package flowmeta

import (
	"context"
	"net"
	"net/netip"
	"os"
	"sync"
	"time"

	"github.com/sagernet/sing/common/buf"
	"github.com/sagernet/sing/common/bufio"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/common/pipe"
)

const MaxUDPDatagram = 65535

type udpContextKey struct{}

type udpContext struct {
	pool        *UDPPool
	key         udpSocketKey
	destination netip.AddrPort
}

type udpSocketKey struct {
	source, relay netip.AddrPort
	uid           uint32
	outbound      any
	ipv6          bool
}

// UDPPool belongs to the authenticated loopback listener.
type UDPPool struct {
	mu      sync.Mutex
	sockets map[udpSocketKey]*udpSocket
	opening map[udpSocketKey]chan struct{}
}

func ContextWithUDP(ctx context.Context, pool *UDPPool, header Header, relay netip.AddrPort) context.Context {
	return context.WithValue(ctx, udpContextKey{}, udpContext{
		pool: pool, key: udpSocketKey{source: header.Source, relay: relay, uid: header.UID},
		destination: normalizedPeer(header.Destination),
	})
}

func HasUDPContext(ctx context.Context) bool {
	return ctx.Value(udpContextKey{}) != nil
}

func ListenUDP(ctx context.Context, outbound any, peer netip.AddrPort, listen func() (net.PacketConn, error)) (net.PacketConn, error) {
	state, ok := ctx.Value(udpContextKey{}).(udpContext)
	if !ok || !peer.IsValid() || normalizedPeer(peer) != state.destination {
		return listen()
	}
	peer = normalizedPeer(peer)
	key := state.key
	key.outbound, key.ipv6 = outbound, peer.Addr().Is6()
	pool := state.pool
	for {
		pool.mu.Lock()
		if shared := pool.sockets[key]; shared != nil {
			if shared.leases[peer] != nil {
				pool.mu.Unlock()
				return listen()
			}
			lease := shared.addLease(peer)
			pool.mu.Unlock()
			return lease, nil
		}
		if pending := pool.opening[key]; pending != nil {
			pool.mu.Unlock()
			select {
			case <-pending:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if pool.opening == nil {
			pool.opening = make(map[udpSocketKey]chan struct{})
		}
		pending := make(chan struct{})
		pool.opening[key] = pending
		pool.mu.Unlock()

		conn, err := listen()
		var shared *udpSocket
		var lease *udpLease
		if err == nil {
			packetConn := bufio.NewPacketConn(conn)
			batchWriter, _ := bufio.CreatePacketBatchWriter(packetConn)
			shared = &udpSocket{
				conn: packetConn, batchWriter: batchWriter, pool: pool, key: key,
				leases: make(map[netip.AddrPort]*udpLease), writeGate: make(chan struct{}, 1),
			}
			lease = shared.addLease(peer)
		}
		pool.mu.Lock()
		if shared != nil {
			if pool.sockets == nil {
				pool.sockets = make(map[udpSocketKey]*udpSocket)
			}
			pool.sockets[key] = shared
		}
		delete(pool.opening, key)
		close(pending)
		pool.mu.Unlock()
		if err != nil {
			return nil, err
		}
		go shared.read()
		return lease, nil
	}
}

func (s *udpSocket) addLease(peer netip.AddrPort) *udpLease {
	lease := &udpLease{
		socket: s, peer: peer, packets: make(chan datagram, 64), done: make(chan struct{}),
		readDeadline: pipe.MakeDeadline(), writeDeadline: pipe.MakeDeadline(),
	}
	s.leases[peer] = lease
	return lease
}

type udpSocket struct {
	conn                N.NetPacketConn
	batchWriter         N.PacketBatchWriter
	pool                *UDPPool
	key                 udpSocketKey
	leases              map[netip.AddrPort]*udpLease
	writeGate           chan struct{}
	writeMu             sync.Mutex
	activeWrite         *udpLease
	socketWriteDeadline time.Time
}

type datagram struct {
	buffer *buf.Buffer
	source M.Socksaddr
}

func normalizedPeer(addr netip.AddrPort) netip.AddrPort {
	return netip.AddrPortFrom(addr.Addr().Unmap(), addr.Port())
}

func (s *udpSocket) read() {
	defer s.close()
	options := N.ReadWaitOptions{MTU: MaxUDPDatagram, FrontHeadroom: MaxHeader}
	read := func() (*buf.Buffer, M.Socksaddr, error) {
		buffer := options.NewPacketBuffer()
		source, err := s.conn.ReadPacket(buffer)
		return buffer, source, err
	}
	if waiter, ok := bufio.CreatePacketReadWaiter(s.conn); ok {
		waiter.InitializeReadWaiter(options)
		read = waiter.WaitReadPacket
	}
	reader, _ := bufio.CreatePacketBatchReadWaiter(s.conn)
	for {
		buffer, source, err := read()
		if err != nil {
			buffer.Release()
			return
		}
		s.pool.mu.Lock()
		accepted := s.dispatch(buffer, source)
		batch := reader != nil && len(s.leases) > 1
		s.pool.mu.Unlock()
		if !accepted {
			buffer.Release()
		}
		if batch {
			// Read only datagrams already available on the socket after the first wakeup.
			options.BatchSize = 8
			reader.InitializeReadWaiter(options)
			s.readBatch(reader)
			return
		}
	}
}

func (s *udpSocket) readBatch(reader N.PacketBatchReadWaiter) {
	for {
		buffers, sources, err := reader.WaitReadPackets()
		if err != nil {
			buf.ReleaseMulti(buffers)
			return
		}
		s.pool.mu.Lock()
		for i, buffer := range buffers {
			if !s.dispatch(buffer, sources[i]) {
				buffer.Release()
			}
		}
		s.pool.mu.Unlock()
	}
}

// dispatch runs with the pool lock held and reports whether it took buffer ownership.
func (s *udpSocket) dispatch(buffer *buf.Buffer, source M.Socksaddr) bool {
	peer := normalizedPeer(source.AddrPort())
	if !peer.IsValid() || peer.Addr().Is6() != s.key.ipv6 {
		return false
	}
	lease := s.leases[peer]
	if lease == nil {
		for _, candidate := range s.leases {
			if len(candidate.packets) < cap(candidate.packets) {
				lease = candidate
				break
			}
		}
	}
	if lease == nil || len(lease.packets) == cap(lease.packets) {
		return false
	}
	if len(lease.packets) > 0 && buffer.Len()+MaxHeader <= buf.UDPBufferSize {
		// Keep a backlog of small datagrams from retaining large receive buffers.
		packet := buf.NewSize(buffer.Len() + MaxHeader)
		packet.Resize(MaxHeader, 0)
		_, _ = packet.Write(buffer.Bytes())
		lease.packets <- datagram{packet, source}
		return false
	}
	lease.packets <- datagram{buffer, source}
	return true
}

func (s *udpSocket) close() {
	s.pool.mu.Lock()
	for _, lease := range s.leases {
		lease.closeLocked()
	}
	clear(s.leases)
	if s.pool.sockets[s.key] == s {
		delete(s.pool.sockets, s.key)
	}
	s.pool.mu.Unlock()
	_ = s.conn.Close()
}

type udpLease struct {
	socket                      *udpSocket
	peer                        netip.AddrPort
	packets                     chan datagram
	done                        chan struct{}
	readDeadline, writeDeadline pipe.Deadline
	writeDeadlineAt             time.Time // guarded by socket.writeMu
}

func (l *udpLease) ReadFrom(b []byte) (int, net.Addr, error) {
	p, err := l.nextPacket()
	if err != nil {
		return 0, nil, err
	}
	defer p.buffer.Release()
	return copy(b, p.buffer.Bytes()), p.source.UDPAddr(), nil
}

func (l *udpLease) ReadPacket(buffer *buf.Buffer) (M.Socksaddr, error) {
	p, err := l.nextPacket()
	if err != nil {
		return M.Socksaddr{}, err
	}
	defer p.buffer.Release()
	buffer.Truncate(copy(buffer.FreeBytes(), p.buffer.Bytes()))
	return p.source, nil
}

func (l *udpLease) CreateReadWaiter() (N.PacketReadWaiter, bool) {
	return &udpReadWaiter{lease: l}, true
}

type udpReadWaiter struct {
	lease   *udpLease
	options N.ReadWaitOptions
}

func (w *udpReadWaiter) InitializeReadWaiter(options N.ReadWaitOptions) bool {
	w.options = options
	return false
}

func (w *udpReadWaiter) WaitReadPacket() (*buf.Buffer, M.Socksaddr, error) {
	p, err := w.lease.nextPacket()
	if err != nil {
		return nil, M.Socksaddr{}, err
	}
	return w.options.Copy(p.buffer), p.source, nil
}

func (l *udpLease) nextPacket() (datagram, error) {
	deadline := l.readDeadline.Wait()
	select {
	case <-l.done:
		return datagram{}, net.ErrClosed
	case <-deadline:
		return datagram{}, os.ErrDeadlineExceeded
	default:
	}
	select {
	case <-l.done:
		return datagram{}, net.ErrClosed
	case <-deadline:
		return datagram{}, os.ErrDeadlineExceeded
	case p, ok := <-l.packets:
		if !ok {
			return datagram{}, net.ErrClosed
		}
		select {
		case <-l.done:
			p.buffer.Release()
			return datagram{}, net.ErrClosed
		default:
		}
		return p, nil
	}
}

func (l *udpLease) WriteTo(b []byte, peer net.Addr) (int, error) {
	if err := l.beginWrite(); err != nil {
		return 0, err
	}
	n, err := l.socket.conn.WriteTo(b, peer)
	return n, l.endWrite(err)
}

func (l *udpLease) WritePacket(buffer *buf.Buffer, peer M.Socksaddr) error {
	if err := l.beginWrite(); err != nil {
		buffer.Release()
		return err
	}
	return l.endWrite(l.socket.conn.WritePacket(buffer, peer))
}

func (l *udpLease) CreatePacketBatchWriter() (N.PacketBatchWriter, bool) {
	if l.socket.batchWriter == nil {
		return nil, false
	}
	return l, true
}

func (l *udpLease) WritePacketBatch(buffers []*buf.Buffer, peers []M.Socksaddr) error {
	if len(buffers) == 0 || len(buffers) != len(peers) {
		buf.ReleaseMulti(buffers)
		return os.ErrInvalid
	}
	if len(buffers) == 1 {
		return l.WritePacket(buffers[0], peers[0])
	}
	if err := l.beginWrite(); err != nil {
		buf.ReleaseMulti(buffers)
		return err
	}
	return l.endWrite(l.socket.batchWriter.WritePacketBatch(buffers, peers))
}

func (l *udpLease) beginWrite() error {
	s := l.socket
	select {
	case s.writeGate <- struct{}{}:
	default:
		select {
		case s.writeGate <- struct{}{}:
		case <-l.done:
			return net.ErrClosed
		case <-l.writeDeadline.Wait():
			return os.ErrDeadlineExceeded
		}
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	select {
	case <-l.done:
		<-s.writeGate
		return net.ErrClosed
	default:
	}
	if !l.writeDeadlineAt.IsZero() && !time.Now().Before(l.writeDeadlineAt) {
		<-s.writeGate
		return os.ErrDeadlineExceeded
	}
	if err := s.setWriteDeadline(l.writeDeadlineAt); err != nil {
		<-s.writeGate
		return err
	}
	s.activeWrite = l
	return nil
}

func (l *udpLease) endWrite(err error) error {
	s := l.socket
	s.writeMu.Lock()
	s.activeWrite = nil
	s.writeMu.Unlock()
	<-s.writeGate
	if err != nil {
		select {
		case <-l.done:
			return net.ErrClosed
		default:
		}
	}
	return err
}

// Only the active writer's deadline applies to the physical socket.
func (s *udpSocket) setWriteDeadline(deadline time.Time) error {
	if s.socketWriteDeadline.Equal(deadline) {
		return nil
	}
	if err := s.conn.SetWriteDeadline(deadline); err != nil {
		return err
	}
	s.socketWriteDeadline = deadline
	return nil
}

func (l *udpLease) closeLocked() {
	close(l.done)
	s := l.socket
	s.writeMu.Lock()
	if s.activeWrite == l {
		_ = s.setWriteDeadline(time.Now())
	}
	s.writeMu.Unlock()
	close(l.packets)
	for p := range l.packets {
		p.buffer.Release()
	}
}

func (l *udpLease) Close() error {
	s := l.socket
	s.pool.mu.Lock()
	if s.leases[l.peer] != l {
		s.pool.mu.Unlock()
		return nil
	}
	delete(s.leases, l.peer)
	l.closeLocked()
	if len(s.leases) == 0 {
		delete(s.pool.sockets, s.key)
		s.pool.mu.Unlock()
		return s.conn.Close()
	}
	s.pool.mu.Unlock()
	return nil
}

func (l *udpLease) LocalAddr() net.Addr { return l.socket.conn.LocalAddr() }
func (l *udpLease) SetDeadline(t time.Time) error {
	l.readDeadline.Set(t)
	return l.SetWriteDeadline(t)
}
func (l *udpLease) SetReadDeadline(t time.Time) error {
	l.readDeadline.Set(t)
	return nil
}
func (l *udpLease) SetWriteDeadline(t time.Time) error {
	s := l.socket
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	select {
	case <-l.done:
		return net.ErrClosed
	default:
	}
	l.writeDeadlineAt = t
	l.writeDeadline.Set(t)
	if s.activeWrite == l {
		return s.setWriteDeadline(t)
	}
	return nil
}
