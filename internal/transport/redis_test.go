package transport

import (
	"bufio"
	"context"
	"net"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeRedis is a minimal RESP server: it records every command and answers
// from reply (or +OK by default).
type fakeRedis struct {
	ln    net.Listener
	mu    sync.Mutex
	cmds  [][]string
	conns int
	reply func(cmd []string) string
}

func newFakeRedis(t *testing.T) *fakeRedis {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeRedis{ln: ln}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			f.mu.Lock()
			f.conns++
			f.mu.Unlock()
			go f.serve(c)
		}
	}()
	return f
}

func (f *fakeRedis) url() string { return "redis://" + f.ln.Addr().String() }

func (f *fakeRedis) serve(c net.Conn) {
	defer c.Close()
	rd := bufio.NewReader(c)
	for {
		v, err := readReply(rd) // a command is an array of bulk strings
		if err != nil {
			return
		}
		arr := v.([]any)
		cmd := make([]string, len(arr))
		for i, a := range arr {
			cmd[i] = a.(string)
		}
		f.mu.Lock()
		f.cmds = append(f.cmds, cmd)
		reply := f.reply
		f.mu.Unlock()
		out := "+OK\r\n"
		if reply != nil {
			out = reply(cmd)
		}
		if out == "close" {
			return
		}
		if _, err := c.Write([]byte(out)); err != nil {
			return
		}
	}
}

func (f *fakeRedis) setReply(fn func(cmd []string) string) {
	f.mu.Lock()
	f.reply = fn
	f.mu.Unlock()
}

func (f *fakeRedis) connCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.conns
}

func (f *fakeRedis) commands() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]string(nil), f.cmds...)
}

func TestParseRedisURL(t *testing.T) {
	cases := []struct {
		in   string
		want redisOptions
	}{
		{"redis://127.0.0.1:6379/0", redisOptions{network: "tcp", addr: "127.0.0.1:6379"}},
		{"redis://localhost", redisOptions{network: "tcp", addr: "localhost:6379"}},
		{"redis://:secret@h:1/3", redisOptions{network: "tcp", addr: "h:1", password: "secret", db: 3}},
		{"redis://bob:secret@h:1", redisOptions{network: "tcp", addr: "h:1", user: "bob", password: "secret"}},
		{"redis://secret@h:1", redisOptions{network: "tcp", addr: "h:1", password: "secret"}},
		{"unix:///run/redis.sock?db=2", redisOptions{network: "unix", addr: "/run/redis.sock", db: 2}},
	}
	for _, c := range cases {
		got, err := parseRedisURL(c.in)
		if err != nil {
			t.Fatalf("%s: %v", c.in, err)
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %+v, want %+v", c.in, got, c.want)
		}
	}
	tlsOpts, err := parseRedisURL("rediss://h.example:6380")
	if err != nil || tlsOpts.tls == nil || tlsOpts.tls.ServerName != "h.example" {
		t.Errorf("rediss: got %+v, %v", tlsOpts, err)
	}
	for _, bad := range []string{"http://h", "redis://h/x", "unix://"} {
		if _, err := parseRedisURL(bad); err == nil {
			t.Errorf("%s: expected error", bad)
		}
	}
}

func TestRedisPublish(t *testing.T) {
	f := newFakeRedis(t)
	r, err := NewRedis(strings.Replace(f.url(), "redis://", "redis://u:p@", 1)+"/2", "ns", "node1", 1500*time.Millisecond, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	f.setReply(func(cmd []string) string {
		switch cmd[0] {
		case "PUBLISH":
			return ":1\r\n"
		case "XADD":
			return "$15\r\n1700000000000-0\r\n"
		}
		return "+OK\r\n"
	})
	ctx := context.Background()
	if err := r.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	msg := `{"a":"line1\r\nline2"}`
	for range 2 {
		if err := r.Publish(ctx, []byte(msg)); err != nil {
			t.Fatal(err)
		}
	}
	want := [][]string{
		{"AUTH", "u", "p"},
		{"SELECT", "2"},
		{"PING"},
		{"PUBLISH", "ns:node1", msg},
		{"SET", "ns:node1:latest", msg, "PX", "1500"},
		{"XADD", "ns:node1:stream", "MAXLEN", "~", "100", "*", "data", msg},
		{"PUBLISH", "ns:node1", msg},
		{"SET", "ns:node1:latest", msg, "PX", "1500"},
		{"XADD", "ns:node1:stream", "MAXLEN", "~", "100", "*", "data", msg},
	}
	if got := f.commands(); !reflect.DeepEqual(got, want) {
		t.Errorf("commands:\n got %q\nwant %q", got, want)
	}
	if f.connCount() != 1 {
		t.Errorf("connections = %d, want 1", f.connCount())
	}
}

func TestRedisErrorReplyKeepsConnection(t *testing.T) {
	f := newFakeRedis(t)
	r, _ := NewRedis(f.url(), "ns", "n", 0, 0)
	defer r.Close()
	f.setReply(func(cmd []string) string {
		if cmd[0] == "SET" {
			return "-WRONGTYPE nope\r\n"
		}
		return ":0\r\n"
	})
	err := r.Publish(context.Background(), []byte("x"))
	if err == nil || !strings.Contains(err.Error(), "WRONGTYPE") {
		t.Fatalf("err = %v, want WRONGTYPE", err)
	}
	f.setReply(nil)
	if err := r.Publish(context.Background(), []byte("x")); err != nil {
		t.Fatal(err)
	}
	if f.connCount() != 1 {
		t.Errorf("connections = %d, want 1 (error reply must not drop the connection)", f.connCount())
	}
	// no TTL and no stream: plain SET, no XADD
	cmds := f.commands()
	if last := cmds[len(cmds)-1]; !reflect.DeepEqual(last, []string{"SET", "ns:n:latest", "x"}) {
		t.Errorf("last command = %q", last)
	}
}

func TestRedisReconnectsAfterNetworkError(t *testing.T) {
	f := newFakeRedis(t)
	r, _ := NewRedis(f.url(), "ns", "n", 0, 0)
	defer r.Close()
	var dropped atomic.Bool
	f.setReply(func(cmd []string) string {
		if cmd[0] == "PUBLISH" && dropped.CompareAndSwap(false, true) {
			return "close"
		}
		return "+OK\r\n"
	})
	if err := r.Publish(context.Background(), []byte("x")); err == nil {
		t.Fatal("expected error after the server closed the connection")
	}
	if err := r.Publish(context.Background(), []byte("x")); err != nil {
		t.Fatalf("after reconnect: %v", err)
	}
	if f.connCount() != 2 {
		t.Errorf("connections = %d, want 2", f.connCount())
	}
}

func TestRedisContextTimeout(t *testing.T) {
	f := newFakeRedis(t)
	r, _ := NewRedis(f.url(), "ns", "n", 0, 0)
	defer r.Close()
	block := make(chan struct{})
	defer close(block)
	f.setReply(func(cmd []string) string { <-block; return "+OK\r\n" })

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := r.Ping(ctx)
	if err == nil {
		t.Fatal("expected timeout")
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("took %v, the context deadline was not honoured", d)
	}
}

func TestRedisDialError(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	r, _ := NewRedis("redis://"+addr, "ns", "n", 0, 0)
	if err := r.Ping(context.Background()); err == nil {
		t.Fatal("expected dial error")
	}
}
