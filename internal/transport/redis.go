package transport

import (
	"context"
	"time"

	"github.com/redis/go-redis/v9"
)

// Redis publishes every snapshot to a pub/sub channel, keeps the latest one
// under a key and optionally appends to a capped stream for history.
//
//	PUBLISH <prefix>:<node>          snapshot JSON
//	SET     <prefix>:<node>:latest   snapshot JSON (with TTL)
//	XADD    <prefix>:<node>:stream   MAXLEN ~ N  data=<json>
type Redis struct {
	rdb       *redis.Client
	channel   string
	latestKey string
	streamKey string
	ttl       time.Duration
	streamMax int64
}

func NewRedis(url, prefix, nodeID string, ttl time.Duration, streamMax int64) (*Redis, error) {
	opt, err := redis.ParseURL(url)
	if err != nil {
		return nil, err
	}
	opt.PoolSize = 4
	opt.WriteTimeout = 2 * time.Second
	base := prefix + ":" + nodeID
	return &Redis{
		rdb:       redis.NewClient(opt),
		channel:   base,
		latestKey: base + ":latest",
		streamKey: base + ":stream",
		ttl:       ttl,
		streamMax: streamMax,
	}, nil
}

func (r *Redis) Ping(ctx context.Context) error { return r.rdb.Ping(ctx).Err() }
func (r *Redis) Close() error                   { return r.rdb.Close() }

func (r *Redis) Publish(ctx context.Context, msg []byte) error {
	_, err := r.rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
		p.Publish(ctx, r.channel, msg)
		p.Set(ctx, r.latestKey, msg, r.ttl)
		if r.streamMax > 0 {
			p.XAdd(ctx, &redis.XAddArgs{
				Stream: r.streamKey,
				MaxLen: r.streamMax,
				Approx: true,
				Values: []any{"data", msg},
			})
		}
		return nil
	})
	return err
}
