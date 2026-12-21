package cache

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func startMockRedis(t *testing.T) (string, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	var mu sync.Mutex
	kv := map[string]string{}
	counts := map[string]int64{}

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				r := bufio.NewReader(c)
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					if !strings.HasPrefix(line, "*") {
						return
					}
					argc, _ := strconv.Atoi(strings.TrimSpace(line[1:]))
					args := make([]string, argc)
					for i := 0; i < argc; i++ {
						hdr, err := r.ReadString('\n')
						if err != nil {
							return
						}
						n, _ := strconv.Atoi(strings.TrimSpace(hdr[1:]))
						buf := make([]byte, n+2)
						if _, err := io.ReadFull(r, buf); err != nil {
							return
						}
						args[i] = string(buf[:n])
					}
					cmd := strings.ToUpper(args[0])
					mu.Lock()
					switch cmd {
					case "PING":
						_, _ = fmt.Fprint(c, "+PONG\r\n")
					case "INCR":
						counts[args[1]]++
						_, _ = fmt.Fprintf(c, ":%d\r\n", counts[args[1]])
					case "EXPIRE":
						_, _ = fmt.Fprint(c, ":1\r\n")
					case "SETEX":
						kv[args[1]] = args[3]
						_, _ = fmt.Fprint(c, "+OK\r\n")
					case "GET":
						v, ok := kv[args[1]]
						if !ok {
							_, _ = fmt.Fprint(c, "$-1\r\n")
						} else {
							_, _ = fmt.Fprintf(c, "$%d\r\n%s\r\n", len(v), v)
						}
					case "DEL":
						deleted := 0
						for _, k := range args[1:] {
							if _, ok := kv[k]; ok {
								delete(kv, k)
								deleted++
							}
						}
						_, _ = fmt.Fprintf(c, ":%d\r\n", deleted)
					default:
						_, _ = fmt.Fprint(c, "-ERR unknown command\r\n")
					}
					mu.Unlock()
				}
			}(conn)
		}
	}()

	return ln.Addr().String(), func() { _ = ln.Close() }
}

func TestRedisClientAndFailOpen(t *testing.T) {
	addr, closeFn := startMockRedis(t)
	defer closeFn()

	ctx := context.Background()
	r := NewRedis("redis://" + addr)
	if err := r.Ping(ctx); err != nil {
		t.Fatalf("ping failed: %v", err)
	}

	if err := r.SetEX(ctx, "k1", 5*time.Second, `{"ok":true}`); err != nil {
		t.Fatalf("setex failed: %v", err)
	}
	got, hit, err := r.Get(ctx, "k1")
	if err != nil || !hit || got != `{"ok":true}` {
		t.Fatalf("get = (%q, %t, %v), want hit", got, hit, err)
	}
	if err := r.Del(ctx, "k1"); err != nil {
		t.Fatalf("del failed: %v", err)
	}
	_, hit, err = r.Get(ctx, "k1")
	if err != nil || hit {
		t.Fatalf("expected miss after del, got hit=%t err=%v", hit, err)
	}

	// Rate limit: 2 allowed, 3rd rejected.
	for i := 0; i < 2; i++ {
		allowed, _, err := r.AllowRateLimit(ctx, "rl:test", 2, time.Minute)
		if err != nil || !allowed {
			t.Fatalf("call %d should be allowed, got allowed=%t err=%v", i+1, allowed, err)
		}
	}
	allowed, rem, err := r.AllowRateLimit(ctx, "rl:test", 2, time.Minute)
	if err != nil || allowed || rem != 0 {
		t.Fatalf("3rd call should be blocked, got allowed=%t rem=%d err=%v", allowed, rem, err)
	}

	// Fail open when Redis is closed.
	closeFn()
	allowed, _, _ = r.AllowRateLimit(ctx, "rl:test", 2, time.Minute)
	if !allowed {
		t.Fatal("expected fail-open when Redis is unreachable")
	}
}
