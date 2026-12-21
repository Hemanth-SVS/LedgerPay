package cache

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Redis is a minimal, zero-dependency RESP2 client for rate limiting and short-lived caching.
// When addr is empty or Redis is unreachable, callers should fail open so core ledger writes stay available.
type Redis struct {
	addr     string
	password string
	dialer   net.Dialer
}

// NewRedis parses a redis:// URL or host:port address. Empty input returns nil (disabled).
func NewRedis(raw string) *Redis {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	addr := raw
	password := ""
	if strings.HasPrefix(raw, "redis://") || strings.HasPrefix(raw, "rediss://") {
		if u, err := url.Parse(raw); err == nil && u.Host != "" {
			addr = u.Host
			if p, ok := u.User.Password(); ok {
				password = p
			}
		}
	}
	if !strings.Contains(addr, ":") {
		addr += ":6379"
	}
	return &Redis{
		addr:     addr,
		password: password,
		dialer:   net.Dialer{Timeout: 300 * time.Millisecond},
	}
}

func (r *Redis) Ping(ctx context.Context) error {
	if r == nil {
		return errors.New("redis disabled")
	}
	resp, err := r.do(ctx, "PING")
	if err != nil {
		return err
	}
	if resp != "PONG" {
		return fmt.Errorf("unexpected ping response: %q", resp)
	}
	return nil
}

// AllowRateLimit increments a fixed-window counter and returns whether the request is within limit.
func (r *Redis) AllowRateLimit(ctx context.Context, key string, limit int64, window time.Duration) (allowed bool, remaining int64, err error) {
	if r == nil || limit <= 0 {
		return true, limit, nil
	}
	secs := int64(window.Seconds())
	if secs < 1 {
		secs = 1
	}
	countStr, err := r.do(ctx, "INCR", key)
	if err != nil {
		return true, limit, err
	}
	count, err := strconv.ParseInt(countStr, 10, 64)
	if err != nil {
		return true, limit, err
	}
	if count == 1 {
		_, _ = r.do(ctx, "EXPIRE", key, strconv.FormatInt(secs, 10))
	}
	if count > limit {
		return false, 0, nil
	}
	return true, limit - count, nil
}

func (r *Redis) Get(ctx context.Context, key string) (string, bool, error) {
	if r == nil {
		return "", false, nil
	}
	val, err := r.do(ctx, "GET", key)
	if errors.Is(err, errNilBulk) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return val, true, nil
}

func (r *Redis) SetEX(ctx context.Context, key string, ttl time.Duration, value string) error {
	if r == nil {
		return nil
	}
	secs := int64(ttl.Seconds())
	if secs < 1 {
		secs = 1
	}
	_, err := r.do(ctx, "SETEX", key, strconv.FormatInt(secs, 10), value)
	return err
}

func (r *Redis) Del(ctx context.Context, keys ...string) error {
	if r == nil || len(keys) == 0 {
		return nil
	}
	args := append([]string{"DEL"}, keys...)
	_, err := r.do(ctx, args...)
	return err
}

var errNilBulk = errors.New("redis nil")

func (r *Redis) do(ctx context.Context, args ...string) (string, error) {
	conn, err := r.dialer.DialContext(ctx, "tcp", r.addr)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(500 * time.Millisecond))

	rw := bufio.NewReadWriter(bufio.NewReader(conn), bufio.NewWriter(conn))
	if r.password != "" {
		if err := writeRESP(rw.Writer, "AUTH", r.password); err != nil {
			return "", err
		}
		if err := rw.Writer.Flush(); err != nil {
			return "", err
		}
		if _, err := readRESP(rw.Reader); err != nil {
			return "", err
		}
	}

	if err := writeRESP(rw.Writer, args...); err != nil {
		return "", err
	}
	if err := rw.Writer.Flush(); err != nil {
		return "", err
	}
	return readRESP(rw.Reader)
}

func writeRESP(w *bufio.Writer, args ...string) error {
	if _, err := fmt.Fprintf(w, "*%d\r\n", len(args)); err != nil {
		return err
	}
	for _, arg := range args {
		if _, err := fmt.Fprintf(w, "$%d\r\n%s\r\n", len(arg), arg); err != nil {
			return err
		}
	}
	return nil
}

func readRESP(r *bufio.Reader) (string, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return "", err
	}
	if len(line) < 3 {
		return "", fmt.Errorf("malformed resp line: %q", line)
	}
	prefix := line[0]
	payload := strings.TrimSuffix(strings.TrimSuffix(line[1:], "\n"), "\r")
	switch prefix {
	case '+', ':':
		return payload, nil
	case '-':
		return "", errors.New(payload)
	case '$':
		n, err := strconv.Atoi(payload)
		if err != nil {
			return "", err
		}
		if n < 0 {
			return "", errNilBulk
		}
		buf := make([]byte, n+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return "", err
		}
		return string(buf[:n]), nil
	default:
		return "", fmt.Errorf("unsupported resp prefix %q", prefix)
	}
}
