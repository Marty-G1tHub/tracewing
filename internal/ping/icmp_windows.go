//go:build windows

package ping

import (
	"context"
	"encoding/binary"
	"net"
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

// Windows 的 IcmpSendEcho（iphlpapi.dll）：普通用户即可调用，不需要管理员。
var (
	iphlp         = syscall.NewLazyDLL("iphlpapi.dll")
	pIcmpCreate   = iphlp.NewProc("IcmpCreateFile")
	pIcmpClose    = iphlp.NewProc("IcmpCloseHandle")
	pIcmpSendEcho = iphlp.NewProc("IcmpSendEcho")
)

const (
	ipSuccess         = 0
	ipDestNetUnreach  = 11002
	ipTimedOut        = 11010
	ipTTLExpired      = 11013
	ipTTLExpiredReasm = 11014
)

type ipOptionInfo struct {
	Ttl         uint8
	Tos         uint8
	Flags       uint8
	OptionsSize uint8
	OptionsData uintptr
}

type winICMP struct{}

func newICMP() Pinger {
	if pIcmpCreate.Find() != nil || pIcmpSendEcho.Find() != nil {
		return nil
	}
	return winICMP{}
}

func (winICMP) Name() string { return "icmp(IcmpSendEcho)" }

func (winICMP) Ping(ctx context.Context, dst net.IP, ttl int, timeout time.Duration) Reply {
	if ctx.Err() != nil {
		return Reply{Kind: Error, Err: "canceled"}
	}
	d4 := dst.To4()
	if d4 == nil {
		return Reply{Kind: Error, Err: "仅支持 IPv4"}
	}
	h, _, _ := pIcmpCreate.Call()
	if h == 0 || h == ^uintptr(0) {
		return Reply{Kind: Error, Err: "IcmpCreateFile 失败"}
	}
	defer pIcmpClose.Call(h)

	payload := []byte("tracewing-probe-0123456789abcdef")
	buf := make([]byte, 512)
	var opt *ipOptionInfo
	if ttl > 0 {
		opt = &ipOptionInfo{Ttl: uint8(ttl)}
	}
	// 目标地址：网络字节序的 uint32，内存布局 = IPv4 字节顺序（小端机上 LittleEndian 读出）。
	addr := binary.LittleEndian.Uint32(d4)
	ms := uint32(timeout / time.Millisecond)
	if ms == 0 {
		ms = 1
	}
	t0 := time.Now()
	n, _, lastErr := pIcmpSendEcho.Call(h, uintptr(addr),
		uintptr(unsafe.Pointer(&payload[0])), uintptr(len(payload)),
		uintptr(unsafe.Pointer(opt)),
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), uintptr(ms))
	runtime.KeepAlive(payload)
	runtime.KeepAlive(opt)
	runtime.KeepAlive(buf)
	rtt := time.Since(t0)

	// ICMP_ECHO_REPLY: Address u32 @0, Status u32 @4
	// 注意：在收到中间路由器的 TTL 超时（11013）或目的不可达（11002–11005）时，
	// 许多 Windows 版本上 IcmpSendEcho 返回 n == 0，但仍在 buf 中写入了路由器地址与状态码，
	// 或通过 GetLastError 返回错误码；不能直接把 n == 0 一概吞成 Timeout。
	from := net.IPv4(buf[0], buf[1], buf[2], buf[3])
	hasFrom := buf[0]|buf[1]|buf[2]|buf[3] != 0
	status := binary.LittleEndian.Uint32(buf[4:8])
	if n == 0 {
		if status == 0 {
			if errno, ok := lastErr.(syscall.Errno); ok {
				status = uint32(errno)
			}
		}
		if hasFrom && (status == ipTTLExpired || status == ipTTLExpiredReasm) {
			return Reply{Kind: Expired, RTT: rtt, From: from}
		}
		if hasFrom && status >= ipDestNetUnreach && status <= 11005 {
			return Reply{Kind: Unreach, RTT: rtt, From: from}
		}
		if status == 0 || status == ipTimedOut {
			return Reply{Kind: Timeout}
		}
		return Reply{Kind: Error, Err: "ICMP status " + itoa(int(status))}
	}
	switch status {
	case ipSuccess:
		return Reply{Kind: Echo, RTT: rtt, From: from}
	case ipTTLExpired, ipTTLExpiredReasm:
		return Reply{Kind: Expired, RTT: rtt, From: from}
	case ipTimedOut:
		return Reply{Kind: Timeout}
	default:
		if status >= ipDestNetUnreach && status <= 11005 {
			return Reply{Kind: Unreach, RTT: rtt, From: from}
		}
		return Reply{Kind: Error, Err: "ICMP status " + itoa(int(status))}
	}
}
