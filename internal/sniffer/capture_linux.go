//go:build linux

package sniffer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// enough for IPv4 (max 60) / IPv6 (40) header + L4 ports
const snapLen = 128

// Run opens Workers AF_PACKET sockets per interface (joined in a fanout group)
// and blocks until ctx is cancelled.
func (s *Sniffer) Run(ctx context.Context) error {
	if len(s.opts.Ifaces) == 0 {
		return errors.New("sniffer: no interfaces")
	}
	var fds []int
	defer func() {
		for _, fd := range fds {
			unix.Close(fd)
		}
	}()

	var wg sync.WaitGroup
	for i, name := range s.opts.Ifaces {
		ifi, err := net.InterfaceByName(name)
		if err != nil {
			return fmt.Errorf("sniffer: interface %s: %w", name, err)
		}
		fanoutID := (os.Getpid() + i) & 0xffff
		for w := 0; w < s.opts.Workers; w++ {
			fd, err := openSocket(ifi.Index, fanoutID, s.opts.Workers > 1)
			if err != nil {
				return fmt.Errorf("sniffer: %s: %w", name, err)
			}
			fds = append(fds, fd)
			sh := s.newShard()
			wg.Add(1)
			go func() {
				defer wg.Done()
				s.readLoop(ctx, fd, sh)
			}()
		}
		slog.Info("sniffer started", "iface", name, "workers", s.opts.Workers)
	}
	s.active.Store(true)
	defer s.active.Store(false)
	wg.Wait()
	return nil
}

func openSocket(ifindex, fanoutID int, fanout bool) (int, error) {
	// SOCK_DGRAM: kernel strips the link-layer header, we get the L3 packet.
	fd, err := unix.Socket(unix.AF_PACKET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, int(htons(unix.ETH_P_ALL)))
	if err != nil {
		return -1, fmt.Errorf("socket(AF_PACKET): %w (needs CAP_NET_RAW)", err)
	}
	fail := func(op string, err error) (int, error) {
		unix.Close(fd)
		return -1, fmt.Errorf("%s: %w", op, err)
	}
	if err := unix.Bind(fd, &unix.SockaddrLinklayer{Protocol: htons(unix.ETH_P_ALL), Ifindex: ifindex}); err != nil {
		return fail("bind", err)
	}
	const rcvbuf = 16 << 20
	if unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_RCVBUFFORCE, rcvbuf) != nil {
		_ = unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_RCVBUF, rcvbuf)
	}
	tv := unix.NsecToTimeval((500 * time.Millisecond).Nanoseconds())
	if err := unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &tv); err != nil {
		return fail("SO_RCVTIMEO", err)
	}
	if fanout {
		arg := fanoutID | unix.PACKET_FANOUT_HASH<<16
		if err := unix.SetsockoptInt(fd, unix.SOL_PACKET, unix.PACKET_FANOUT, arg); err != nil {
			return fail("PACKET_FANOUT", err)
		}
	}
	return fd, nil
}

func (s *Sniffer) readLoop(ctx context.Context, fd int, sh *shard) {
	var (
		buf      [snapLen]byte
		sa       unix.RawSockaddrLinklayer
		lastStat = time.Now()
		now      = time.Now().Unix()
	)
	for ctx.Err() == nil {
		salen := uint32(unsafe.Sizeof(sa))
		// raw recvfrom avoids allocating a Sockaddr per packet; MSG_TRUNC
		// returns the real packet length even though we copy only snapLen.
		r, _, errno := unix.Syscall6(unix.SYS_RECVFROM, uintptr(fd),
			uintptr(unsafe.Pointer(&buf[0])), snapLen, unix.MSG_TRUNC,
			uintptr(unsafe.Pointer(&sa)), uintptr(unsafe.Pointer(&salen)))

		if t := time.Now(); t.Sub(lastStat) > time.Second {
			lastStat, now = t, t.Unix()
			if st, err := unix.GetsockoptTpacketStats(fd, unix.SOL_PACKET, unix.PACKET_STATISTICS); err == nil {
				s.dropped.Add(uint64(st.Drops))
			}
		}
		if errno != 0 {
			if errno == unix.EAGAIN || errno == unix.EINTR {
				continue
			}
			slog.Error("sniffer recvfrom", "err", errno)
			return
		}
		size := uint64(r)
		pkt := buf[:min(int(r), snapLen)]

		var outgoing bool
		switch sa.Pkttype {
		case unix.PACKET_HOST:
		case unix.PACKET_OUTGOING:
			outgoing = true
		default: // broadcast, multicast, other host
			continue
		}

		peer, localPort, l4, ok := parse(pkt, ntohs(sa.Protocol), outgoing)
		if !ok || !s.keep(peer) {
			continue
		}
		if s.opts.InboundOnly && !s.isServicePort(l4, localPort) {
			continue
		}
		sh.account(peer, size, outgoing, now)
	}
}

func (s *Sniffer) isServicePort(l4 uint8, port uint16) bool {
	l := s.listen.Load()
	switch l4 {
	case protoTCP:
		return l.TCP.Has(port)
	case protoUDP:
		return l.UDP.Has(port)
	}
	return false
}

func htons(v uint16) uint16 { return v<<8 | v>>8 }
func ntohs(v uint16) uint16 { return htons(v) }
