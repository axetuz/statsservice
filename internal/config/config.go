package config

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	NodeID   string
	Interval time.Duration

	// HTTP / WebSocket
	ListenAddr  string
	AuthToken   string
	TLSCertFile string
	TLSKeyFile  string

	// Transports
	EnableWS          bool
	EnableRedis       bool
	RedisURL          string
	RedisPrefix       string
	RedisLatestTTL    time.Duration
	RedisStreamMaxLen int64

	// Host access
	ProcRoot     string
	DiskPaths    []string
	HostRoot     string
	IfaceExclude *regexp.Regexp

	// Per-IP traffic (AF_PACKET sniffer)
	SnifferEnabled      bool
	SnifferIfaces       []string
	SnifferWorkers      int
	PeerTTL             time.Duration
	PeersLimit          int
	PeerExcludePrivate  bool
	ConnTrackingEnabled bool

	// Processes
	ProcessTop int

	// Remnanode
	RemnanodeEnabled      bool
	RemnanodeContainer    string
	DockerSocket          string
	XrayAPIAddr           string
	XrayAccessLog         string
	RemnanodePollInterval time.Duration
	RemnanodeAllowControl bool
}

func Load() (*Config, error) {
	host, _ := os.Hostname()
	c := &Config{
		NodeID:   env("NODE_ID", host),
		Interval: envDuration("INTERVAL", time.Second),

		ListenAddr:  env("LISTEN_ADDR", ":8777"),
		AuthToken:   env("AUTH_TOKEN", ""),
		TLSCertFile: env("TLS_CERT_FILE", ""),
		TLSKeyFile:  env("TLS_KEY_FILE", ""),

		RedisURL:          env("REDIS_URL", "redis://127.0.0.1:6379/0"),
		RedisPrefix:       env("REDIS_PREFIX", "nodestats"),
		RedisLatestTTL:    envDuration("REDIS_LATEST_TTL", 30*time.Second),
		RedisStreamMaxLen: int64(envInt("REDIS_STREAM_MAXLEN", 0)),

		ProcRoot:  env("PROC_ROOT", "/proc"),
		HostRoot:  env("HOST_ROOT", "/host"),
		DiskPaths: envList("DISK_PATHS", "/"),

		SnifferEnabled:      envBool("SNIFFER_ENABLED", true),
		SnifferIfaces:       envList("SNIFFER_IFACES", ""),
		SnifferWorkers:      envInt("SNIFFER_WORKERS", 2),
		PeerTTL:             envDuration("PEER_TTL", 5*time.Minute),
		PeersLimit:          envInt("PEERS_LIMIT", 500),
		PeerExcludePrivate:  envBool("PEER_EXCLUDE_PRIVATE", true),
		ConnTrackingEnabled: envBool("CONN_TRACKING_ENABLED", true),

		ProcessTop: envInt("PROCESS_TOP", 20),

		RemnanodeEnabled:      envBool("REMNANODE_ENABLED", true),
		RemnanodeContainer:    env("REMNANODE_CONTAINER", "remnanode"),
		DockerSocket:          env("DOCKER_SOCKET", "/var/run/docker.sock"),
		XrayAPIAddr:           env("XRAY_API_ADDR", "127.0.0.1:61000"),
		XrayAccessLog:         env("XRAY_ACCESS_LOG", ""),
		RemnanodePollInterval: envDuration("REMNANODE_POLL_INTERVAL", 5*time.Second),
		RemnanodeAllowControl: envBool("REMNANODE_ALLOW_CONTROL", false),
	}

	for _, t := range envList("TRANSPORTS", "ws") {
		switch strings.ToLower(t) {
		case "ws", "wss", "websocket":
			c.EnableWS = true
		case "redis":
			c.EnableRedis = true
		default:
			return nil, fmt.Errorf("unknown transport %q", t)
		}
	}

	re, err := regexp.Compile(env("NET_IFACE_EXCLUDE", `^(lo|veth.*|docker.*|br-.*)$`))
	if err != nil {
		return nil, fmt.Errorf("NET_IFACE_EXCLUDE: %w", err)
	}
	c.IfaceExclude = re

	if c.Interval < 100*time.Millisecond {
		return nil, fmt.Errorf("INTERVAL must be >= 100ms")
	}
	if (c.TLSCertFile == "") != (c.TLSKeyFile == "") {
		return nil, fmt.Errorf("both TLS_CERT_FILE and TLS_KEY_FILE must be set")
	}
	if c.RemnanodeAllowControl && c.AuthToken == "" {
		return nil, fmt.Errorf("REMNANODE_ALLOW_CONTROL requires AUTH_TOKEN")
	}
	if c.SnifferWorkers < 1 {
		c.SnifferWorkers = 1
	}
	return c, nil
}

func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if v, err := strconv.Atoi(env(key, "")); err == nil {
		return v
	}
	return def
}

func envBool(key string, def bool) bool {
	if v, err := strconv.ParseBool(env(key, "")); err == nil {
		return v
	}
	return def
}

func envDuration(key string, def time.Duration) time.Duration {
	if v, err := time.ParseDuration(env(key, "")); err == nil {
		return v
	}
	return def
}

func envList(key, def string) []string {
	var out []string
	for _, s := range strings.Split(env(key, def), ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}
