//go:build android || linux

package systemdns

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"
)

const supervisorFD = "ASTERISK_SYSTEM_DNS_FD"

// Only the standalone ROOT run command calls this. A stale environment value
// must not make us close stdin/out/err or a file opened by the runtime.
func takeSupervisor(required bool) net.Conn {
	value, ok := os.LookupEnv(supervisorFD)
	if !ok {
		return nil
	}
	_ = os.Unsetenv(supervisorFD)
	raw, err := strconv.ParseUint(value, 10, 31)
	if err != nil || raw < 3 {
		return nil
	}
	fd := int(raw)
	addr, err := syscall.Getsockname(fd)
	if _, unix := addr.(*syscall.SockaddrUnix); err != nil || !unix {
		return nil
	}
	syscall.CloseOnExec(fd)
	file := os.NewFile(uintptr(fd), "asterisk-system-dns")
	defer file.Close()
	if !required {
		return nil
	}
	kind, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_TYPE)
	if err != nil || kind != syscall.SOCK_STREAM {
		return nil
	}
	if _, err := syscall.Getpeername(fd); err != nil {
		return nil
	}
	cred, err := syscall.GetsockoptUcred(fd, syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	if err != nil || cred.Uid != uint32(os.Geteuid()) {
		return nil
	}
	// FileConn duplicates the inherited endpoint for Go's poller with CLOEXEC.
	conn, err := net.FileConn(file)
	if err != nil {
		return nil
	}
	return conn
}

// One worker owns both sources in order, including publishing and reaping.
// Stop closes the active stream to interrupt any read (even Java's first frame)
// and joins the worker. Serialize source changes with stop, never network I/O.
type snapshotObserver struct {
	launch  func() (net.Conn, func(), error)
	publish func([]string)
	failed  func(error)

	mu      sync.Mutex
	stopped bool
	active  net.Conn
}

func (o *snapshotObserver) start(required bool, budget time.Duration) (func(), error) {
	native := takeSupervisor(required)
	if !required {
		return func() {}, nil
	}
	ready := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		o.run(native, budget, ready)
	}()
	if err := <-ready; err != nil {
		<-done
		return nil, err
	}
	return sync.OnceFunc(func() {
		o.mu.Lock()
		o.stopped = true
		o.closeActive()
		o.mu.Unlock()
		<-done
	}), nil
}

// Caller holds mu. The losing side of a stop/read race sees a nil connection.
func (o *snapshotObserver) closeActive() {
	if o.active != nil {
		_ = o.active.Close()
		o.active = nil
	}
}

func (o *snapshotObserver) run(native net.Conn, budget time.Duration, ready chan<- error) {
	started := false
	publish := func(servers []string) {
		o.publish(servers)
		if !started {
			started = true
			ready <- nil
		}
	}
	if native != nil {
		// Unsupported supervisors, timeouts and broken streams all fall back.
		_ = o.stream(native, true, budget, publish)
	}
	o.mu.Lock()
	if o.stopped {
		o.mu.Unlock()
		return
	}
	conn, wait, err := o.launch()
	o.mu.Unlock()
	if err == nil {
		defer wait()
		err = o.stream(conn, false, 10*time.Second, publish)
	}
	if !started {
		ready <- err
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.stopped {
		o.failed(err)
	}
}

func (o *snapshotObserver) stream(conn net.Conn, subscribe bool, budget time.Duration, publish func([]string)) error {
	o.mu.Lock()
	if o.stopped {
		o.mu.Unlock()
		return conn.Close()
	}
	o.active = conn
	o.mu.Unlock()
	var previous []string
	defer func() {
		o.mu.Lock()
		o.closeActive()
		if !o.stopped && previous != nil {
			o.publish(nil) // Never serve stale DNS during fallback or shutdown.
		}
		o.mu.Unlock()
	}()
	if err := conn.SetDeadline(time.Now().Add(budget)); err != nil {
		return err
	}
	if subscribe {
		if _, err := io.WriteString(conn, "SUBSCRIBE 1\n"); err != nil {
			return err
		}
	}
	reader := bufio.NewReaderSize(conn, MaxFrame)
	for {
		frame, err := reader.ReadSlice('\n')
		if err != nil {
			return err
		}
		servers, err := decodeSnapshot(frame)
		if err != nil {
			return fmt.Errorf("system DNS snapshot: %w", err)
		}
		if previous == nil {
			if err := conn.SetDeadline(time.Time{}); err != nil {
				return err
			}
		} else if slices.Equal(previous, servers) {
			continue
		}
		o.mu.Lock()
		if o.stopped {
			o.mu.Unlock()
			return net.ErrClosed
		}
		publish(servers)
		o.mu.Unlock()
		previous = servers
	}
}
