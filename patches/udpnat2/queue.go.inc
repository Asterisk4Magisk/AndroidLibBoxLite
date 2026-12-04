func (c *natConn) refresh() {
	c.cache.RefreshLiveValue(c.key, c)
}

// deliver and Close synchronize queue ownership through handlerAccess.
func (c *natConn) deliver(buffer *buf.Buffer, destination M.Socksaddr) {
	c.handlerAccess.RLock()
	select {
	case <-c.doneChan:
		c.handlerAccess.RUnlock()
		buffer.Release()
		return
	default:
	}
	if handler := c.handler; handler != nil {
		options := c.readWaitOptions
		c.handlerAccess.RUnlock()
		handler.NewPacketEx(options.Copy(buffer), destination)
		return
	}
	packet := N.NewPacketBuffer()
	*packet = N.PacketBuffer{Buffer: buffer, Destination: destination}
	select {
	case c.packetChan <- packet:
	default:
		releasePacket(packet)
	}
	c.handlerAccess.RUnlock()
}

func releasePacket(packet *N.PacketBuffer) {
	packet.Buffer.Release()
	N.PutPacketBuffer(packet)
}

func (c *natConn) nextPacket(wait bool) (*N.PacketBuffer, error) {
	select {
	case <-c.doneChan:
		return nil, io.ErrClosedPipe
	default:
	}
	var packet *N.PacketBuffer
	if wait {
		select {
		case packet = <-c.packetChan:
		case <-c.doneChan:
			return nil, io.ErrClosedPipe
		case <-c.readDeadline.Wait():
			return nil, os.ErrDeadlineExceeded
		}
	} else {
		select {
		case packet = <-c.packetChan:
		default:
			return nil, nil
		}
	}
	select {
	case <-c.doneChan:
		releasePacket(packet)
		return nil, io.ErrClosedPipe
	default:
		return packet, nil
	}
}

func (c *natConn) waitOptions() N.ReadWaitOptions {
	c.handlerAccess.RLock()
	options := c.readWaitOptions
	c.handlerAccess.RUnlock()
	return options
}

func (c *natConn) WaitReadPacket() (*buf.Buffer, M.Socksaddr, error) {
	packet, err := c.nextPacket(true)
	if err != nil {
		return nil, M.Socksaddr{}, err
	}
	buffer, destination := c.waitOptions().Copy(packet.Buffer), packet.Destination
	N.PutPacketBuffer(packet)
	return buffer, destination, nil
}

func (c *natConn) CreatePacketBatchReadWaiter() (N.PacketBatchReadWaiter, bool) {
	return c, true
}

func (c *natConn) WaitReadPackets() (buffers []*buf.Buffer, destinations []M.Socksaddr, err error) {
	packet, err := c.nextPacket(true)
	if err != nil {
		return nil, nil, err
	}
	options := c.waitOptions()
	for {
		buffers = append(buffers, options.Copy(packet.Buffer))
		destinations = append(destinations, packet.Destination)
		N.PutPacketBuffer(packet)
		if len(buffers) >= options.BatchSize {
			return
		}
		packet, err = c.nextPacket(false)
		if err != nil {
			buf.ReleaseMulti(buffers)
			return nil, nil, err
		}
		if packet == nil {
			return
		}
	}
}

func (c *natConn) SetHandler(handler N.UDPHandlerEx) {
	options := N.NewReadWaitOptions(nil, handler)
	c.handlerAccess.Lock()
	select {
	case <-c.doneChan:
		c.handlerAccess.Unlock()
		common.Close(handler)
		return
	default:
	}
	c.handler = handler
	c.readWaitOptions = options
	c.handlerAccess.Unlock()
	for {
		packet, err := c.nextPacket(false)
		if err != nil || packet == nil {
			return
		}
		handler.NewPacketEx(options.Copy(packet.Buffer), packet.Destination)
		N.PutPacketBuffer(packet)
	}
}
