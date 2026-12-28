// Copyright 2026, Asterisk4Magisk contributors
// SPDX-License-Identifier: LGPL-3.0

//go:build unix

package powerhint

import (
	"net"
	"os"
	"strconv"
	"syscall"
)

// Start adopts the private stream once, before the CLI starts child processes.
// FileConn duplicates it with close-on-exec. Losing the stream always releases waiters.
func Start() func() {
	noop := func() {}
	raw, ok := os.LookupEnv("ASTERISK_POWER_FD")
	if !ok {
		return noop
	}
	os.Unsetenv("ASTERISK_POWER_FD")
	fd, err := strconv.Atoi(raw)
	if err != nil || fd < 3 || os.Geteuid() != 0 {
		return noop
	}
	// The current snapshot is queued before exec. Never wait for a writer
	// that does not implement the optional startup handshake.
	var value [1]byte
	n, _, _ := syscall.Recvfrom(fd, value[:], syscall.MSG_DONTWAIT)
	f := os.NewFile(uintptr(fd), "asterisk-power")
	if f == nil {
		return noop
	}
	conn, err := net.FileConn(f)
	f.Close()
	if err != nil {
		return noop
	}
	if n == 1 {
		setDeferred(value[0] == 1)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer conn.Close()
		defer setDeferred(false)
		// Consume every transition. Even sleep and resume arriving together
		// must invalidate any AutoSwitch decision made before sleep.
		for {
			if _, err := conn.Read(value[:]); err != nil || value[0] > 1 {
				return
			}
			setDeferred(value[0] == 1)
		}
	}()
	return func() {
		conn.Close()
		<-done
	}
}
