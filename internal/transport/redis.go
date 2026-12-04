package transport

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Redis publishes every snapshot to a pub/sub channel, keeps the latest one
// under a key and optionally appends to a capped stream for history.
//
//	PUBLISH <prefix>:<node>          snapshot JSON
//	SET     <prefix>:<node>:latest   snapshot JSON (with TTL)
//	XADD    <prefix>:<node>:stream   MAXLEN ~ N  data=<json>
//
// It speaks RESP over a single connection instead of using go-redis: that
// library alone needs ~1 GB of RAM to compile, which kills builds on small
// servers, and only three commands are used here. The connection is opened
// lazily and reopened after any network error.
type Redis struct {
	opts      redisOptions
	channel   string
	latestKey string
	streamKey string
	ttl       time.Duration
	streamMax int64

	mu   sync.Mutex
	conn net.Conn
	rd   *bufio.Reader
	wr   *bufio.Writer
}

const (
	redisDialTimeout = 5 * time.Second
	redisIOTimeout   = 3 * time.Second
)

type redisOptions struct {
	network, addr  string
	user, password string
	db             int
	tls            *tls.Config
}

// RedisError is an error reply from the server (-ERR ...).
type RedisError string

func (e RedisError) Error() string { return string(e) }

func NewRedis(rawURL, prefix, nodeID string, ttl time.Duration, streamMax int64) (*Redis, error) {
	opts, err := parseRedisURL(rawURL)
	if err != nil {
		return nil, err
	}
	base := prefix + ":" + nodeID
	return &Redis{
		opts:      opts,
		channel:   base,
		latestKey: base + ":latest",
		streamKey: base + ":stream",
		ttl:       ttl,
		streamMax: streamMax,
	}, nil
}

// parseRedisURL accepts redis://[user:pass@]host[:port][/db],
// rediss://... (TLS) and unix://[user:pass@]/path/to.sock[?db=N].
func parseRedisURL(raw string) (redisOptions, error) {
	var o redisOptions
	u, err := url.Parse(raw)
	if err != nil {
		return o, fmt.Errorf("redis url: %w", err)
	}
	if u.User != nil {
		o.user = u.User.Username()
		o.password, _ = u.User.Password()
		if _, ok := u.User.Password(); !ok {
			// redis://secret@host means a password without a user
			o.user, o.password = "", o.user
		}
	}
	dbStr := ""
	switch u.Scheme {
	case "redis", "rediss":
		host, port := u.Hostname(), u.Port()
		if host == "" {
			host = "localhost"
		}
		if port == "" {
			port = "6379"
		}
		o.network, o.addr = "tcp", net.JoinHostPort(host, port)
		dbStr = strings.Trim(u.Path, "/")
		if u.Scheme == "rediss" {
			o.tls = &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
		}
	case "unix":
		if u.Path == "" {
			return o, errors.New("redis url: unix socket path is empty")
		}
		o.network, o.addr = "unix", u.Path
		dbStr = u.Query().Get("db")
	default:
		return o, fmt.Errorf("redis url: unsupported scheme %q (want redis, rediss or unix)", u.Scheme)
	}
	if dbStr != "" {
		if o.db, err = strconv.Atoi(dbStr); err != nil || o.db < 0 {
			return o, fmt.Errorf("redis url: invalid db %q", dbStr)
		}
	}
	return o, nil
}

func (r *Redis) Ping(ctx context.Context) error {
	_, err := r.do(ctx, [][]string{{"PING"}})
	return err
}

func (r *Redis) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closeLocked()
}

func (r *Redis) Publish(ctx context.Context, msg []byte) error {
	m := string(msg)
	set := []string{"SET", r.latestKey, m}
	if r.ttl > 0 {
		set = append(set, "PX", strconv.FormatInt(max(r.ttl.Milliseconds(), 1), 10))
	}
	cmds := [][]string{{"PUBLISH", r.channel, m}, set}
	if r.streamMax > 0 {
		cmds = append(cmds, []string{"XADD", r.streamKey, "MAXLEN", "~", strconv.FormatInt(r.streamMax, 10), "*", "data", m})
	}
	_, err := r.do(ctx, cmds)
	return err
}

// do sends the commands as one pipeline and reads every reply. It returns the
// first error reply, if any; a network or protocol error also drops the
// connection so the next call reconnects.
func (r *Redis) do(ctx context.Context, cmds [][]string) ([]any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if r.conn == nil {
		if err := r.connectLocked(ctx); err != nil {
			return nil, err
		}
	}
	replies, err := r.roundTrip(ctx, cmds)
	if err != nil {
		var re RedisError
		if !errors.As(err, &re) {
			r.closeLocked()
			if cerr := ctx.Err(); cerr != nil {
				err = fmt.Errorf("redis: %w (%v)", cerr, err)
			}
		}
	}
	return replies, err
}

func (r *Redis) connectLocked(ctx context.Context) error {
	d := net.Dialer{Timeout: redisDialTimeout}
	conn, err := d.DialContext(ctx, r.opts.network, r.opts.addr)
	if err != nil {
		return fmt.Errorf("redis: dial %s: %w", r.opts.addr, err)
	}
	if r.opts.tls != nil {
		tc := tls.Client(conn, r.opts.tls)
		if err := tc.HandshakeContext(ctx); err != nil {
			conn.Close()
			return fmt.Errorf("redis: tls handshake: %w", err)
		}
		conn = tc
	}
	r.conn, r.rd, r.wr = conn, bufio.NewReader(conn), bufio.NewWriter(conn)

	var setup [][]string
	switch {
	case r.opts.user != "":
		setup = append(setup, []string{"AUTH", r.opts.user, r.opts.password})
	case r.opts.password != "":
		setup = append(setup, []string{"AUTH", r.opts.password})
	}
	if r.opts.db != 0 {
		setup = append(setup, []string{"SELECT", strconv.Itoa(r.opts.db)})
	}
	if len(setup) > 0 {
		if _, err := r.roundTrip(ctx, setup); err != nil {
			r.closeLocked()
			return fmt.Errorf("redis: connection setup: %w", err)
		}
	}
	return nil
}

func (r *Redis) closeLocked() error {
	if r.conn == nil {
		return nil
	}
	err := r.conn.Close()
	r.conn, r.rd, r.wr = nil, nil, nil
	return err
}

func (r *Redis) roundTrip(ctx context.Context, cmds [][]string) ([]any, error) {
	deadline := time.Now().Add(redisIOTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	r.conn.SetDeadline(deadline)
	// cancellation unblocks pending I/O by moving the deadline into the past
	conn := r.conn
	stop := context.AfterFunc(ctx, func() { conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()

	for _, c := range cmds {
		writeCommand(r.wr, c)
	}
	if err := r.wr.Flush(); err != nil {
		return nil, err
	}
	replies := make([]any, len(cmds))
	var firstErr error
	for i := range cmds {
		v, err := readReply(r.rd)
		if err != nil {
			var re RedisError
			if !errors.As(err, &re) {
				return nil, err
			}
			if firstErr == nil {
				firstErr = fmt.Errorf("redis %s: %w", cmds[i][0], err)
			}
		}
		replies[i] = v
	}
	return replies, firstErr
}

func writeCommand(w *bufio.Writer, args []string) {
	w.WriteByte('*')
	w.WriteString(strconv.Itoa(len(args)))
	w.WriteString("\r\n")
	for _, a := range args {
		w.WriteByte('$')
		w.WriteString(strconv.Itoa(len(a)))
		w.WriteString("\r\n")
		w.WriteString(a)
		w.WriteString("\r\n")
	}
}

// readReply reads one RESP2 reply: simple string, error, integer, bulk string
// (nil when absent) or array. An error reply is returned as RedisError.
func readReply(rd *bufio.Reader) (any, error) {
	line, err := rd.ReadString('\n')
	if err != nil {
		return nil, err
	}
	if len(line) < 3 || line[len(line)-2] != '\r' {
		return nil, fmt.Errorf("redis: malformed reply %q", line)
	}
	kind, body := line[0], line[1:len(line)-2]
	switch kind {
	case '+':
		return body, nil
	case '-':
		return nil, RedisError(body)
	case ':':
		return strconv.ParseInt(body, 10, 64)
	case '$':
		n, err := strconv.Atoi(body)
		if err != nil {
			return nil, fmt.Errorf("redis: bad bulk length %q", body)
		}
		if n < 0 {
			return nil, nil
		}
		buf := make([]byte, n+2)
		if _, err := io.ReadFull(rd, buf); err != nil {
			return nil, err
		}
		return string(buf[:n]), nil
	case '*':
		n, err := strconv.Atoi(body)
		if err != nil {
			return nil, fmt.Errorf("redis: bad array length %q", body)
		}
		if n < 0 {
			return nil, nil
		}
		arr := make([]any, n)
		var firstErr error
		for i := range arr {
			v, err := readReply(rd)
			if err != nil {
				var re RedisError
				if !errors.As(err, &re) {
					return nil, err
				}
				if firstErr == nil {
					firstErr = err
				}
			}
			arr[i] = v
		}
		return arr, firstErr
	default:
		return nil, fmt.Errorf("redis: unexpected reply type %q", kind)
	}
}
