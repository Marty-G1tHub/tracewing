//go:build linux

package ping

import (
	"context"
	"encoding/binary"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Linux 实现两种方式：
//   - 原始套接字（需要 CAP_NET_RAW，agent 的 systemd 单元只授予这一项能力）：可发任意 TTL，
//     能收到途中路由器的“TTL 超时”，因此能做逐跳 traceroute；进程内共享单 socket + 中心分发，
//     避免并发探测时内核对 N 个 raw socket 做 O(N^2) 包拷贝并钉死大量 OS 线程；
//   - 非特权 ICMP 数据报套接字（需要 net.ipv4.ping_group_range 放行）：只能得到目标的回应，没有逐跳。
type linICMP struct{ raw bool }

func newICMP() Pinger {
	if fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_RAW, syscall.IPPROTO_ICMP); err == nil {
		syscall.Close(fd)
		return linICMP{raw: true}
	}
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, syscall.IPPROTO_ICMP)
	if err != nil {
		return nil
	}
	syscall.Close(fd)
	return linICMP{}
}

func (l linICMP) Name() string {
	if l.raw {
		return "icmp(raw)"
	}
	return "icmp(dgram)"
}

// Hops 说明能否做逐跳探测（只有原始套接字可以）。
func (l linICMP) Hops() bool { return l.raw }

func csum(b []byte) uint16 {
	var s uint32
	for i := 0; i+1 < len(b); i += 2 {
		s += uint32(b[i])<<8 | uint32(b[i+1])
	}
	if len(b)%2 == 1 {
		s += uint32(b[len(b)-1]) << 8
	}
	s = (s >> 16) + (s & 0xffff)
	s += s >> 16
	return ^uint16(s)
}

var seq atomic.Uint32

type rawMatch struct {
	kind Kind
	from net.IP
	at   time.Time
}

type rawHub struct {
	fd     int
	id     uint16
	sendMu sync.Mutex
	mu     sync.Mutex
	wait   map[uint16]chan rawMatch
}

var (
	hubMu  sync.Mutex
	shared *rawHub
)

func getRawHub() (*rawHub, error) {
	hubMu.Lock()
	defer hubMu.Unlock()
	if shared != nil {
		return shared, nil
	}
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_RAW, syscall.IPPROTO_ICMP)
	if err != nil {
		return nil, err
	}
	h := &rawHub{
		fd:   fd,
		id:   uint16(os.Getpid()),
		wait: map[uint16]chan rawMatch{},
	}
	go h.recvLoop()
	shared = h
	return h, nil
}

func (h *rawHub) recvLoop() {
	buf := make([]byte, 1500)
	for {
		n, from, err := syscall.Recvfrom(h.fd, buf, 0)
		if err != nil {
			if err == syscall.EINTR || err == syscall.EAGAIN || err == syscall.EWOULDBLOCK {
				continue
			}
			return
		}
		at := time.Now()
		src, ok := from.(*syscall.SockaddrInet4)
		if !ok {
			continue
		}
		k, sq, ok := parseRawPacket(buf[:n], h.id)
		if !ok {
			continue
		}
		ip := make(net.IP, 4)
		copy(ip, src.Addr[:])
		h.mu.Lock()
		ch := h.wait[sq]
		if ch != nil {
			delete(h.wait, sq)
		}
		h.mu.Unlock()
		if ch != nil {
			select {
			case ch <- rawMatch{kind: k, from: ip, at: at}:
			default:
			}
		}
	}
}

func (l linICMP) Ping(ctx context.Context, dst net.IP, ttl int, timeout time.Duration) Reply {
	d4 := dst.To4()
	if d4 == nil {
		return Reply{Kind: Error, Err: "仅支持 IPv4"}
	}
	if l.raw {
		return rawPing(ctx, d4, ttl, timeout)
	}
	return dgramPing(ctx, d4, ttl, timeout)
}

// rawPing：通过进程内共享 rawHub 发送 Echo，按 (id, seq) 认领 Echo Reply / TTL 超时 / 不可达。
func rawPing(ctx context.Context, d4 net.IP, ttl int, timeout time.Duration) Reply {
	if ctx.Err() != nil {
		return Reply{Kind: Error, Err: "canceled"}
	}
	h, err := getRawHub()
	if err != nil {
		return Reply{Kind: Error, Err: err.Error()}
	}
	sq := uint16(seq.Add(1))
	msg := make([]byte, 8+24)
	msg[0] = 8
	binary.BigEndian.PutUint16(msg[4:], h.id)
	binary.BigEndian.PutUint16(msg[6:], sq)
	for i := 8; i < len(msg); i++ {
		msg[i] = byte(i)
	}
	binary.BigEndian.PutUint16(msg[2:], csum(msg))
	var sa syscall.SockaddrInet4
	copy(sa.Addr[:], d4)

	ch := make(chan rawMatch, 1)
	h.mu.Lock()
	h.wait[sq] = ch
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		if h.wait[sq] == ch {
			delete(h.wait, sq)
		}
		h.mu.Unlock()
	}()

	setTTL := ttl
	if setTTL <= 0 {
		setTTL = 64
	}
	h.sendMu.Lock()
	_ = syscall.SetsockoptInt(h.fd, syscall.IPPROTO_IP, syscall.IP_TTL, setTTL)
	t0 := time.Now()
	err = syscall.Sendto(h.fd, msg, 0, &sa)
	h.sendMu.Unlock()
	if err != nil {
		return Reply{Kind: Error, Err: err.Error()}
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case m := <-ch:
		rtt := m.at.Sub(t0)
		if rtt < 0 {
			rtt = 0
		}
		return Reply{Kind: m.kind, RTT: rtt, From: m.from}
	case <-timer.C:
		return Reply{Kind: Timeout}
	case <-ctx.Done():
		return Reply{Kind: Error, Err: "canceled"}
	}
}

// parseRawPacket 解析原始套接字收到的 IPv4 包（含 IP 头），筛选出属于本进程 wantID 的回应及其 seq。
func parseRawPacket(b []byte, wantID uint16) (Kind, uint16, bool) {
	if len(b) < 20 {
		return "", 0, false
	}
	ihl := int(b[0]&0x0f) * 4
	if ihl < 20 || len(b) < ihl+8 {
		return "", 0, false
	}
	ic := b[ihl:]
	switch ic[0] {
	case 0: // Echo Reply
		if binary.BigEndian.Uint16(ic[4:]) == wantID {
			return Echo, binary.BigEndian.Uint16(ic[6:]), true
		}
	case 11, 3: // TTL 超时 / 目的不可达：负载是原始 IP 头 + 原始 ICMP 前 8 字节
		in := ic[8:]
		if len(in) < 28 {
			return "", 0, false
		}
		ihl2 := int(in[0]&0x0f) * 4
		if ihl2 < 20 || len(in) < ihl2+8 || in[9] != 1 || in[ihl2] != 8 {
			return "", 0, false
		}
		if binary.BigEndian.Uint16(in[ihl2+4:]) == wantID {
			sq := binary.BigEndian.Uint16(in[ihl2+6:])
			if ic[0] == 11 {
				return Expired, sq, true
			}
			return Unreach, sq, true
		}
	}
	return "", 0, false
}

// parseRawReply 解析原始套接字收到的 IPv4 包（含 IP 头），判断是不是对 (id, sq) 这次探测的回应。
func parseRawReply(b []byte, id, sq uint16) (Kind, bool) {
	k, gotSq, ok := parseRawPacket(b, id)
	if !ok || gotSq != sq {
		return "", false
	}
	return k, true
}

func dgramPing(ctx context.Context, d4 net.IP, ttl int, timeout time.Duration) Reply {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, syscall.IPPROTO_ICMP)
	if err != nil {
		return Reply{Kind: Error, Err: err.Error()}
	}
	f := os.NewFile(uintptr(fd), "icmp")
	defer f.Close()
	if ttl > 0 {
		syscall.SetsockoptInt(fd, syscall.IPPROTO_IP, syscall.IP_TTL, ttl)
	}
	msg := make([]byte, 16)
	msg[0] = 8 // echo request
	binary.BigEndian.PutUint16(msg[6:], uint16(seq.Add(1)))
	binary.BigEndian.PutUint16(msg[2:], csum(msg))
	var sa syscall.SockaddrInet4
	copy(sa.Addr[:], d4)
	t0 := time.Now()
	if err := syscall.Sendto(fd, msg, 0, &sa); err != nil {
		return Reply{Kind: Error, Err: err.Error()}
	}
	deadline := t0.Add(timeout)
	buf := make([]byte, 512)
	for {
		if ctx.Err() != nil {
			return Reply{Kind: Error, Err: "canceled"}
		}
		left := time.Until(deadline)
		if left <= 0 {
			return Reply{Kind: Timeout}
		}
		tv := syscall.NsecToTimeval(int64(minDur(left, 200*time.Millisecond)))
		syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &tv)
		n, from, err := syscall.Recvfrom(fd, buf, 0)
		if err == nil {
			if n >= 1 && buf[0] == 0 {
				var ip net.IP
				if s, ok := from.(*syscall.SockaddrInet4); ok {
					ip = net.IP(s.Addr[:]).To4()
				}
				return Reply{Kind: Echo, RTT: time.Since(t0), From: ip}
			}
			continue
		}
		if err == syscall.EAGAIN || err == syscall.EWOULDBLOCK || err == syscall.EINTR {
			continue
		}
		return Reply{Kind: Error, Err: err.Error()}
	}
}

func minDur(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}
