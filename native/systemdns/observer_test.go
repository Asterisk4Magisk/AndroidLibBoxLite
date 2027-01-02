//go:build android || linux

package systemdns

import (
	"errors"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	firstFrame = "{\"version\":1,\"servers\":[\"192.0.2.1:53\"]}\n"
	nextFrame  = "{\"version\":1,\"servers\":[\"[2001:db8::1]:53\"]}\n"
	emptyFrame = "{\"version\":1,\"servers\":[]}\n"
)

func testConn(t *testing.T, fd int) net.Conn {
	t.Helper()
	file := os.NewFile(uintptr(fd), "test-socket")
	conn, err := net.FileConn(file)
	file.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return conn
}

func testPair(t *testing.T) [2]int {
	t.Helper()
	pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	return pair
}

func supervisorPeer(t *testing.T) net.Conn {
	t.Helper()
	pair := testPair(t)
	t.Setenv(supervisorFD, strconv.Itoa(pair[0]))
	return testConn(t, pair[1])
}

func sendFrames(t *testing.T, conn net.Conn, data string) {
	t.Helper()
	if _, err := io.WriteString(conn, data); err != nil {
		t.Fatal(err)
	}
}

func checkSubscription(t *testing.T, peer net.Conn) {
	t.Helper()
	const want = "SUBSCRIBE 1\n"
	buf := make([]byte, len(want))
	if _, err := io.ReadFull(peer, buf); err != nil || string(buf) != want {
		t.Fatalf("subscription: %q, %v", buf, err)
	}
}

func checkClosed(t *testing.T, peer net.Conn) {
	t.Helper()
	if n, err := peer.Read(make([]byte, 1)); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("expected EOF without further data, got %d bytes and %v", n, err)
	}
}

type observerTest struct {
	*snapshotObserver
	java   net.Conn
	events chan string
}

func newObserverTest(t *testing.T) *observerTest {
	t.Helper()
	t.Setenv(supervisorFD, "")
	pair := testPair(t)
	app, java := testConn(t, pair[0]), testConn(t, pair[1])
	events := make(chan string, 32)
	observer := &snapshotObserver{
		launch: func() (net.Conn, func(), error) {
			events <- "launch"
			return app, func() { events <- "reaped" }, nil
		},
		publish: func(servers []string) {
			if servers == nil {
				events <- "clear"
			} else {
				events <- strings.Join(servers, ",")
			}
		},
		failed: func(error) { events <- "fatal" },
	}
	return &observerTest{observer, java, events}
}

func (o *observerTest) begin(t *testing.T, required bool, budget time.Duration) func() {
	t.Helper()
	stop, err := o.start(required, budget)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	if _, ok := os.LookupEnv(supervisorFD); ok {
		t.Fatal("FD environment was not consumed")
	}
	return stop
}

func (o *observerTest) want(t *testing.T, want ...string) {
	t.Helper()
	for _, event := range want {
		select {
		case got := <-o.events:
			if event != got {
				t.Fatalf("event %q, want %q", got, event)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("missing event %q", event)
		}
	}
}

func (o *observerTest) noMore(t *testing.T) {
	t.Helper()
	select {
	case event := <-o.events:
		t.Fatalf("unexpected event after stop: %q", event)
	default:
	}
}

func TestObserverUnusedFD(t *testing.T) {
	o := newObserverTest(t)
	peer := supervisorPeer(t)
	o.begin(t, false, time.Second)()
	checkClosed(t, peer)
	o.noMore(t)
}

func TestObserverNative(t *testing.T) {
	o := newObserverTest(t)
	peer := supervisorPeer(t)
	sendFrames(t, peer, emptyFrame+firstFrame+firstFrame+nextFrame)
	stop := o.begin(t, true, time.Second)
	checkSubscription(t, peer)
	o.want(t, "", "192.0.2.1:53", "[2001:db8::1]:53")
	concurrentStop(t, stop)
	checkClosed(t, peer)
	o.noMore(t)
}

func TestObserverInitialFallback(t *testing.T) {
	for name, data := range map[string]string{
		"missing": "", "malformed FD": "", "EOF": "", "timeout": "{",
		"unsupported": "UNSUPPORTED\n", "bad version": "{\"version\":2,\"servers\":[]}\n",
		"oversize": strings.Repeat("x", MaxFrame),
	} {
		t.Run(name, func(t *testing.T) {
			o := newObserverTest(t)
			var peer net.Conn
			switch name {
			case "missing":
				if err := os.Unsetenv(supervisorFD); err != nil {
					t.Fatal(err)
				}
			case "malformed FD":
				t.Setenv(supervisorFD, "4x")
			case "EOF":
				supervisorPeer(t).Close()
			default:
				peer = supervisorPeer(t)
				sendFrames(t, peer, data)
			}
			sendFrames(t, o.java, nextFrame)
			stop := o.begin(t, true, 50*time.Millisecond)
			o.want(t, "launch", "[2001:db8::1]:53")
			if peer != nil {
				checkSubscription(t, peer)
				checkClosed(t, peer)
			}
			stop()
			checkClosed(t, o.java)
			o.want(t, "reaped")
			o.noMore(t)
		})
	}
}

func TestObserverRuntimeFallback(t *testing.T) {
	for _, event := range []string{"EOF", "bad frame", "stop during Java handshake"} {
		t.Run(event, func(t *testing.T) {
			o := newObserverTest(t)
			peer := supervisorPeer(t)
			sendFrames(t, peer, firstFrame)
			stop := o.begin(t, true, time.Second)
			checkSubscription(t, peer)
			if event == "bad frame" {
				sendFrames(t, peer, "{}\n")
				checkClosed(t, peer)
			} else {
				peer.Close()
			}
			o.want(t, "192.0.2.1:53", "clear", "launch")
			if event != "stop during Java handshake" {
				sendFrames(t, o.java, firstFrame+nextFrame)
				o.want(t, "192.0.2.1:53", "[2001:db8::1]:53")
			}
			concurrentStop(t, stop)
			checkClosed(t, o.java)
			o.want(t, "reaped")
			o.noMore(t)
		})
	}
}

func concurrentStop(t *testing.T, stop func()) {
	t.Helper()
	var group sync.WaitGroup
	for range 8 {
		group.Go(stop)
	}
	done := make(chan struct{})
	go func() { group.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("concurrent stop blocked")
	}
}

func TestObserverHelperFailure(t *testing.T) {
	t.Run("launch after native disconnect", func(t *testing.T) {
		o := newObserverTest(t)
		o.launch = func() (net.Conn, func(), error) { return nil, nil, errors.New("launch failure") }
		peer := supervisorPeer(t)
		sendFrames(t, peer, firstFrame)
		stop := o.begin(t, true, time.Second)
		peer.Close()
		o.want(t, "192.0.2.1:53", "clear", "fatal")
		stop()
		o.noMore(t)
	})
	t.Run("initial snapshot", func(t *testing.T) {
		o := newObserverTest(t)
		sendFrames(t, o.java, "bad\n")
		if stop, err := o.start(true, time.Second); err == nil || stop != nil {
			t.Fatal("accepted invalid initial Java snapshot")
		}
		o.want(t, "launch", "reaped")
		o.noMore(t)
	})
	t.Run("Java EOF", func(t *testing.T) {
		o := newObserverTest(t)
		sendFrames(t, o.java, firstFrame)
		stop := o.begin(t, true, time.Second)
		o.java.Close()
		o.want(t, "launch", "192.0.2.1:53", "clear", "fatal", "reaped")
		stop()
		o.noMore(t)
	})
}

func TestSupervisorDescriptor(t *testing.T) {
	t.Run("close on exec", func(t *testing.T) {
		peer := supervisorPeer(t)
		conn := takeSupervisor(true)
		if conn == nil {
			t.Fatal("rejected a connected UNIX stream")
		}
		raw, err := conn.(*net.UnixConn).SyscallConn()
		if err != nil {
			t.Fatal(err)
		}
		if err := raw.Control(func(fd uintptr) {
			flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_GETFD, 0)
			if errno != 0 || flags&syscall.FD_CLOEXEC == 0 {
				t.Error("missing CLOEXEC")
			}
		}); err != nil {
			t.Fatal(err)
		}
		conn.Close()
		checkClosed(t, peer)
	})
	for _, kind := range []int{syscall.SOCK_STREAM, syscall.SOCK_DGRAM} {
		fd, err := syscall.Socket(syscall.AF_UNIX, kind, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv(supervisorFD, strconv.Itoa(fd))
		if takeSupervisor(true) != nil {
			t.Fatal("accepted an unconnected or non-stream descriptor")
		}
		if _, err := syscall.Getsockname(fd); err != syscall.EBADF {
			t.Fatalf("unclaimed descriptor %d: %v", fd, err)
		}
	}
}
