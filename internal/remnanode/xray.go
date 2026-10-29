package remnanode

import (
	"context"
	"fmt"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/encoding"
	"google.golang.org/protobuf/encoding/protowire"
)

// Minimal client for xray-core's StatsService (app/stats/command/command.proto).
// Messages are hand-encoded with protowire so we don't depend on xray-core.
const statsService = "/xray.app.stats.command.StatsService/"

type rawCodec struct{}

func (rawCodec) Name() string { return "proto" }
func (rawCodec) Marshal(v any) ([]byte, error) {
	return *(v.(*[]byte)), nil
}
func (rawCodec) Unmarshal(data []byte, v any) error {
	*(v.(*[]byte)) = append([]byte(nil), data...)
	return nil
}

var _ encoding.Codec = rawCodec{}

type XrayClient struct {
	conn *grpc.ClientConn
}

func NewXrayClient(addr string) (*XrayClient, error) {
	conn, err := grpc.NewClient(addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.ForceCodec(rawCodec{})),
	)
	if err != nil {
		return nil, err
	}
	return &XrayClient{conn: conn}, nil
}

func (x *XrayClient) Close() error { return x.conn.Close() }

func (x *XrayClient) call(ctx context.Context, method string, req []byte) ([]byte, error) {
	var resp []byte
	if err := x.conn.Invoke(ctx, statsService+method, &req, &resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// QueryStats returns counters matching pattern, e.g. "user>>>".
func (x *XrayClient) QueryStats(ctx context.Context, pattern string, reset bool) (map[string]int64, error) {
	var req []byte
	req = protowire.AppendTag(req, 1, protowire.BytesType)
	req = protowire.AppendString(req, pattern)
	if reset {
		req = protowire.AppendTag(req, 2, protowire.VarintType)
		req = protowire.AppendVarint(req, 1)
	}
	resp, err := x.call(ctx, "QueryStats", req)
	if err != nil {
		return nil, err
	}
	out := map[string]int64{}
	// QueryStatsResponse { repeated Stat stat = 1; } Stat { string name = 1; int64 value = 2; }
	err = forEachField(resp, func(num protowire.Number, typ protowire.Type, v []byte, _ uint64) error {
		if num != 1 || typ != protowire.BytesType {
			return nil
		}
		var name string
		var value int64
		err := forEachField(v, func(n protowire.Number, t protowire.Type, b []byte, u uint64) error {
			switch {
			case n == 1 && t == protowire.BytesType:
				name = string(b)
			case n == 2 && t == protowire.VarintType:
				value = int64(u)
			}
			return nil
		})
		out[name] = value
		return err
	})
	return out, err
}

// GetAllOnlineUsers returns stat names like "user>>>email>>>online"
// (requires policy statsUserOnline=true, xray >= 25.x).
func (x *XrayClient) GetAllOnlineUsers(ctx context.Context) ([]string, error) {
	resp, err := x.call(ctx, "GetAllOnlineUsers", nil)
	if err != nil {
		return nil, err
	}
	var users []string
	err = forEachField(resp, func(num protowire.Number, typ protowire.Type, v []byte, _ uint64) error {
		if num == 1 && typ == protowire.BytesType {
			users = append(users, string(v))
		}
		return nil
	})
	return users, err
}

// GetStatsOnlineIpList returns ip -> last seen (unix seconds) for one user.
// name has the form "user>>>email>>>online".
func (x *XrayClient) GetStatsOnlineIpList(ctx context.Context, name string) (map[string]int64, error) {
	var req []byte
	req = protowire.AppendTag(req, 1, protowire.BytesType)
	req = protowire.AppendString(req, name)
	resp, err := x.call(ctx, "GetStatsOnlineIpList", req)
	if err != nil {
		return nil, err
	}
	ips := map[string]int64{}
	// GetStatsOnlineIpListResponse { string name = 1; map<string,int64> ips = 2; }
	err = forEachField(resp, func(num protowire.Number, typ protowire.Type, v []byte, _ uint64) error {
		if num != 2 || typ != protowire.BytesType {
			return nil
		}
		var ip string
		var ts int64
		err := forEachField(v, func(n protowire.Number, t protowire.Type, b []byte, u uint64) error {
			switch {
			case n == 1 && t == protowire.BytesType:
				ip = string(b)
			case n == 2 && t == protowire.VarintType:
				ts = int64(u)
			}
			return nil
		})
		ips[ip] = ts
		return err
	})
	return ips, err
}

type SysStats struct {
	NumGoroutine, Uptime uint32
	Alloc, Sys           uint64
}

func (x *XrayClient) GetSysStats(ctx context.Context) (*SysStats, error) {
	resp, err := x.call(ctx, "GetSysStats", nil)
	if err != nil {
		return nil, err
	}
	s := &SysStats{}
	// SysStatsResponse: 1 NumGoroutine, 2 NumGC, 3 Alloc, 4 TotalAlloc, 5 Sys, ..., 10 Uptime
	err = forEachField(resp, func(num protowire.Number, typ protowire.Type, _ []byte, u uint64) error {
		if typ != protowire.VarintType {
			return nil
		}
		switch num {
		case 1:
			s.NumGoroutine = uint32(u)
		case 3:
			s.Alloc = u
		case 5:
			s.Sys = u
		case 10:
			s.Uptime = uint32(u)
		}
		return nil
	})
	return s, err
}

func forEachField(b []byte, fn func(protowire.Number, protowire.Type, []byte, uint64) error) error {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return fmt.Errorf("protowire: bad tag: %w", protowire.ParseError(n))
		}
		b = b[n:]
		var (
			bytesVal []byte
			uintVal  uint64
		)
		switch typ {
		case protowire.VarintType:
			uintVal, n = protowire.ConsumeVarint(b)
		case protowire.BytesType:
			bytesVal, n = protowire.ConsumeBytes(b)
		default:
			n = protowire.ConsumeFieldValue(num, typ, b)
		}
		if n < 0 {
			return fmt.Errorf("protowire: bad field %d: %w", num, protowire.ParseError(n))
		}
		b = b[n:]
		if err := fn(num, typ, bytesVal, uintVal); err != nil {
			return err
		}
	}
	return nil
}
