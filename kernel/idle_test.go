package kernel_test

import (
	"context"
	"net"
	"strconv"
	"syscall"
	"testing"
	"time"
)

func cpuTime(t *testing.T) time.Duration {
	t.Helper()
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		t.Fatal(err)
	}
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}

// An idle server must not burn CPU, even with an idle keep-alive connection,
// and must stop promptly once asked.
func TestIdleServerIsQuietAndStops(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	t.Setenv("SEHA_PORT", strconv.Itoa(port))
	k := boot(t, "local", nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	res := make(chan error, 1)
	go func() { res <- k.Serve(ctx) }()

	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	var c net.Conn
	for range 100 {
		if c, err = net.Dial("tcp", addr); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Write([]byte("GET /v1/health HTTP/1.1\r\nHost: x\r\n\r\n"))
	c.Read(make([]byte, 4096))
	half, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer half.Close()
	half.Write([]byte("GET / HTTP/1.1\r\nHo"))

	time.Sleep(200 * time.Millisecond)
	before := cpuTime(t)
	time.Sleep(2 * time.Second)
	if used := cpuTime(t) - before; used > 300*time.Millisecond {
		t.Errorf("idle server used %v of CPU in 2 s", used)
	}

	cancel()
	select {
	case <-res:
	case <-time.After(3 * time.Second):
		t.Fatal("server still running 3 s after being asked to stop")
	}
}
