// JNexus Ops Platform — By JJ Zhang, Version 1.0
package service

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"sort"
	"sync"
	"time"

	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

// The ping monitors and the AI diagnosis ping probe run the system ping binary
// whenever one is in PATH - unchanged behaviour on hosts and dev machines.
// The container runtime image is a scratch image without system programs, so
// without a ping binary they fall back to a pure-Go ICMP echo over unprivileged
// datagram sockets (SOCK_DGRAM + IPPROTO_ICMP): the same mechanism an
// unprivileged busybox ping uses, gated by net.ipv4.ping_group_range.

const (
	protoICMP   = 1  // IANA assigned number of ICMP for IPv4
	protoICMPv6 = 58 // IANA assigned number of ICMP for IPv6
)

// pingBinary reports whether a ping executable exists in PATH.
var pingBinary = sync.OnceValue(func() bool {
	_, err := exec.LookPath("ping")
	return err == nil
})

type goPingResult struct {
	RTT time.Duration
	IP  net.IP // address the request was sent to
}

// goPing sends one ICMP echo request to host and waits for the matching reply.
func goPing(ctx context.Context, host string, timeout time.Duration) (goPingResult, error) {
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	if err != nil || len(ips) == 0 {
		return goPingResult{}, fmt.Errorf("无法解析主机 %s", host)
	}
	// IPv4 first: the address family the system ping reaches on dual-stack names
	sort.SliceStable(ips, func(i, j int) bool { return ips[i].To4() != nil && ips[j].To4() == nil })
	deadline := time.Now().Add(timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	var lastErr error
	for _, ip := range ips {
		res, err := pingIP(ip, deadline)
		if err == nil {
			return res, nil
		}
		lastErr = err
	}
	return goPingResult{}, lastErr
}

// pingIP echoes one address; every attempt shares the same deadline so a
// failing address family cannot stretch the probe past the monitor timeout.
func pingIP(ip net.IP, deadline time.Time) (goPingResult, error) {
	v4 := ip.To4() != nil
	conn, unprivileged, err := listenICMP(v4)
	if err != nil {
		return goPingResult{}, err
	}
	defer conn.Close()

	proto, echoType := protoICMP, icmp.Type(ipv4.ICMPTypeEcho)
	if !v4 {
		proto, echoType = protoICMPv6, ipv6.ICMPTypeEchoRequest
	}
	// datagram endpoints take a UDP-style peer address, raw sockets a plain IP one
	dst := net.Addr(&net.IPAddr{IP: ip})
	if unprivileged {
		dst = &net.UDPAddr{IP: ip}
	}

	var seqBytes [2]byte
	_, _ = rand.Read(seqBytes[:])
	seq := int(binary.BigEndian.Uint16(seqBytes[:]))
	payload := make([]byte, 32)
	_, _ = rand.Read(payload)
	// nil pseudo-header: IPv4 checksums are calculated here, IPv6 ones by the kernel
	request := icmp.Message{
		Type: echoType, Code: 0,
		Body: &icmp.Echo{ID: os.Getpid() & 0xffff, Seq: seq, Data: payload},
	}
	wire, err := request.Marshal(nil)
	if err != nil {
		return goPingResult{}, err
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return goPingResult{}, err
	}

	start := time.Now()
	if _, err := conn.WriteTo(wire, dst); err != nil {
		return goPingResult{}, fmt.Errorf("发送失败: %w", err)
	}
	buf := make([]byte, 1500)
	for {
		n, peer, err := readReply(conn, unprivileged, v4, buf)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				return goPingResult{}, errors.New("请求超时")
			}
			return goPingResult{}, err
		}
		if isEchoReply(proto, buf[:n], seq, payload) && peer.Equal(ip) {
			return goPingResult{RTT: time.Since(start), IP: ip}, nil
		}
	}
}

// listenICMP opens an unprivileged datagram socket and falls back to a raw one
// when the process may have it (root on a host without a ping binary).
func listenICMP(v4 bool) (conn *icmp.PacketConn, unprivileged bool, err error) {
	datagram, raw := "udp6", "ip6:ipv6-icmp"
	if v4 {
		datagram, raw = "udp4", "ip4:icmp"
	}
	conn, err = icmp.ListenPacket(datagram, wildcard(v4))
	if err == nil {
		return conn, true, nil
	}
	rawConn, rawErr := icmp.ListenPacket(raw, wildcard(v4))
	if rawErr == nil {
		return rawConn, false, nil
	}
	if errors.Is(err, os.ErrPermission) && errors.Is(rawErr, os.ErrPermission) {
		return nil, false, errors.New("内核不允许非特权 ICMP 套接字：请为容器设置 sysctl net.ipv4.ping_group_range=\"0 2147483647\"（deploy/docker-compose.yml 已配置），或授予 NET_RAW 能力")
	}
	return nil, false, err
}

func wildcard(v4 bool) string {
	if v4 {
		return "0.0.0.0"
	}
	return "::"
}

// readReply reads one packet. Raw IPv4 sockets deliver the IP header in front
// of the ICMP message, so those go through the ipv4 wrapper that strips it.
func readReply(conn *icmp.PacketConn, unprivileged, v4 bool, buf []byte) (int, net.IP, error) {
	if !unprivileged && v4 {
		n, _, peer, err := conn.IPv4PacketConn().ReadFrom(buf)
		return n, peerIP(peer), err
	}
	n, peer, err := conn.ReadFrom(buf)
	return n, peerIP(peer), err
}

func peerIP(addr net.Addr) net.IP {
	switch a := addr.(type) {
	case *net.IPAddr:
		return a.IP
	case *net.UDPAddr:
		return a.IP
	}
	return nil
}

// isEchoReply reports whether b is the reply to our request: the echo reply
// type, our sequence number and the identical random payload. The identifier is
// deliberately not compared - on unprivileged sockets the kernel rewrites it.
func isEchoReply(proto int, b []byte, seq int, payload []byte) bool {
	m, err := icmp.ParseMessage(proto, b)
	if err != nil {
		return false
	}
	want := icmp.Type(ipv4.ICMPTypeEchoReply)
	if proto == protoICMPv6 {
		want = ipv6.ICMPTypeEchoReply
	}
	if m.Type != want {
		return false
	}
	echo, ok := m.Body.(*icmp.Echo)
	return ok && echo.Seq == seq && bytes.Equal(echo.Data, payload)
}

// rttMillis rounds a round-trip time up to whole milliseconds, matching the
// resolution of the ping output the exec path parses (and never below 1ms).
func rttMillis(d time.Duration) int {
	ms := (d + time.Millisecond - 1) / time.Millisecond
	if ms < 1 {
		ms = 1
	}
	return int(ms)
}

// goPingProbe is pingProbe's counterpart for hosts without a ping binary: a
// short report in the shape of the ping output the AI diagnosis expects.
func goPingProbe(host string) string {
	res, err := goPing(context.Background(), host, 3*time.Second)
	if err != nil {
		return fmt.Sprintf("PING %s: 56 data bytes\n%v\n1 packets transmitted, 0 packets received, 100%% packet loss",
			host, err)
	}
	return fmt.Sprintf("PING %s (%s): 56 data bytes\n64 bytes from %s: icmp_seq=1 time=%.2f ms\n1 packets transmitted, 1 packets received, 0%% packet loss",
		host, res.IP, res.IP, float64(res.RTT.Microseconds())/1000)
}
