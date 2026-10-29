package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"statsservice/internal/collector"
	"statsservice/internal/config"
	"statsservice/internal/netinfo"
	"statsservice/internal/remnanode"
	"statsservice/internal/sniffer"
	"statsservice/internal/transport"
)

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, nil)))
	if err := run(); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var sn *sniffer.Sniffer
	if cfg.SnifferEnabled {
		ifaces := cfg.SnifferIfaces
		if len(ifaces) == 0 {
			ifaces = netinfo.DefaultRouteIfaces(cfg.ProcRoot)
		}
		sn = sniffer.New(sniffer.Options{
			Ifaces:         ifaces,
			Workers:        cfg.SnifferWorkers,
			TTL:            cfg.PeerTTL,
			ExcludePrivate: cfg.PeerExcludePrivate,
			InboundOnly:    true,
		})
		// prime listening ports before the first packet arrives
		sn.SetListening(netinfo.ListenPorts(cfg.ProcRoot))
		go func() {
			if err := sn.Run(ctx); err != nil {
				slog.Error("per-IP traffic sniffer disabled", "err", err)
			}
		}()
	}

	var rm *remnanode.Manager
	if cfg.RemnanodeEnabled {
		rm = remnanode.New(remnanode.Options{
			Container:     cfg.RemnanodeContainer,
			DockerSocket:  cfg.DockerSocket,
			XrayAPIAddr:   cfg.XrayAPIAddr,
			AccessLogPath: cfg.XrayAccessLog,
			PollInterval:  cfg.RemnanodePollInterval,
			IPTTL:         cfg.PeerTTL,
		})
		go rm.Run(ctx)
	}

	var rds *transport.Redis
	if cfg.EnableRedis {
		rds, err = transport.NewRedis(cfg.RedisURL, cfg.RedisPrefix, cfg.NodeID, cfg.RedisLatestTTL, cfg.RedisStreamMaxLen)
		if err != nil {
			return err
		}
		defer rds.Close()
		pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		if err := rds.Ping(pctx); err != nil {
			slog.Warn("redis not reachable yet, will keep trying", "err", err)
		}
		cancel()
	}

	hub := transport.NewHub()
	srv := newHTTPServer(cfg, hub, rm)
	go func() {
		var err error
		if cfg.TLSCertFile != "" {
			slog.Info("listening (wss/https)", "addr", cfg.ListenAddr)
			err = srv.ListenAndServeTLS(cfg.TLSCertFile, cfg.TLSKeyFile)
		} else {
			slog.Info("listening (ws/http)", "addr", cfg.ListenAddr)
			err = srv.ListenAndServe()
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("http server", "err", err)
			stop()
		}
	}()

	agg := collector.NewAggregator(cfg, sn, rm)
	agg.Collect(time.Now()) // prime deltas
	tick := time.NewTicker(cfg.Interval)
	defer tick.Stop()

	slog.Info("statsservice started", "node", cfg.NodeID, "interval", cfg.Interval,
		"ws", cfg.EnableWS, "redis", cfg.EnableRedis, "sniffer", cfg.SnifferEnabled, "remnanode", cfg.RemnanodeEnabled)

	var redisErrLogged time.Time
	for {
		select {
		case <-ctx.Done():
			sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			return srv.Shutdown(sctx)
		case now := <-tick.C:
			snap := agg.Collect(now)
			msg, err := json.Marshal(snap)
			if err != nil {
				slog.Error("marshal snapshot", "err", err)
				continue
			}
			hub.Publish(msg)
			if rds != nil {
				pctx, cancel := context.WithTimeout(ctx, cfg.Interval)
				if err := rds.Publish(pctx, msg); err != nil && time.Since(redisErrLogged) > 30*time.Second {
					slog.Warn("redis publish", "err", err)
					redisErrLogged = time.Now()
				}
				cancel()
			}
		}
	}
}

func newHTTPServer(cfg *config.Config, hub *transport.Hub, rm *remnanode.Manager) *http.Server {
	mux := http.NewServeMux()
	auth := func(h http.HandlerFunc) http.Handler { return transport.Auth(cfg.AuthToken, h) }

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok"))
	})
	if cfg.EnableWS {
		mux.Handle("GET /ws", auth(hub.ServeWS))
	}
	mux.Handle("GET /api/v1/snapshot", auth(func(w http.ResponseWriter, r *http.Request) {
		msg := hub.Latest()
		if msg == nil {
			http.Error(w, "no data yet", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(msg)
	}))
	if rm != nil && cfg.RemnanodeAllowControl {
		mux.Handle("POST /api/v1/remnanode/restart", auth(func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
			defer cancel()
			if err := rm.Restart(ctx); err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			slog.Info("remnanode restarted via api", "remote", r.RemoteAddr)
			w.WriteHeader(http.StatusNoContent)
		}))
	}
	return &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
}
