package remnanode

import (
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
)

func TestAccessLogLine(t *testing.T) {
	a := NewAccessLog("", time.Minute)
	a.handle("2025/01/02 10:11:12.123456 from 1.2.3.4:51234 accepted tcp:example.com:443 [VLESS_IN >> DIRECT] email: alice")
	a.handle("2025/01/02 10:11:12 from tcp:[2001:db8::1]:51234 accepted udp:8.8.8.8:53 [IN -> OUT] email: bob")
	a.handle("2025/01/02 10:11:12 from 5.6.7.8:1 rejected  proxy/vless/encoding: invalid request")

	p := a.Pairs(time.Now())
	if len(p) != 2 || len(p["alice"]) != 1 || len(p["bob"]) != 1 {
		t.Fatalf("got %v", p)
	}
	for ip := range p["bob"] {
		if ip.String() != "2001:db8::1" {
			t.Fatalf("bob ip %v", ip)
		}
	}
}

func TestDecodeQueryStats(t *testing.T) {
	stat := func(name string, v int64) []byte {
		var b []byte
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendString(b, name)
		b = protowire.AppendTag(b, 2, protowire.VarintType)
		b = protowire.AppendVarint(b, uint64(v))
		return b
	}
	var resp []byte
	for name, v := range map[string]int64{"user>>>alice>>>traffic>>>uplink": 100, "user>>>alice>>>traffic>>>downlink": 5000} {
		resp = protowire.AppendTag(resp, 1, protowire.BytesType)
		resp = protowire.AppendBytes(resp, stat(name, v))
	}

	got := map[string]int64{}
	err := forEachField(resp, func(num protowire.Number, typ protowire.Type, v []byte, _ uint64) error {
		var name string
		var value int64
		forEachField(v, func(n protowire.Number, _ protowire.Type, b []byte, u uint64) error {
			if n == 1 {
				name = string(b)
			} else {
				value = int64(u)
			}
			return nil
		})
		got[name] = value
		return nil
	})
	if err != nil || got["user>>>alice>>>traffic>>>downlink"] != 5000 || got["user>>>alice>>>traffic>>>uplink"] != 100 {
		t.Fatalf("got %v %v", got, err)
	}
}

func TestCounterDelta(t *testing.T) {
	if counterDelta(100, 150) != 50 || counterDelta(100, 30) != 30 {
		t.Fatal("counterDelta")
	}
}
