package service

import (
	"strings"
	"testing"
	"time"

	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

// wire builds the bytes of an ICMP message as the kernel delivers them on
// datagram sockets (no IP header in front).
func wire(t *testing.T, m icmp.Message) []byte {
	t.Helper()
	b, err := m.Marshal(nil)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	return b
}

func echo(t *testing.T, typ icmp.Type, seq int, payload []byte) []byte {
	return wire(t, icmp.Message{Type: typ, Code: 0, Body: &icmp.Echo{ID: 7, Seq: seq, Data: payload}})
}

func TestIsEchoReplyMatchesOnSeqAndPayload(t *testing.T) {
	payload := []byte("0123456789abcdef0123456789abcdef")
	for _, tc := range []struct {
		proto int
		reply icmp.Type
	}{
		{protoICMP, ipv4.ICMPTypeEchoReply},
		{protoICMPv6, ipv6.ICMPTypeEchoReply},
	} {
		if !isEchoReply(tc.proto, echo(t, tc.reply, 42, payload), 42, payload) {
			t.Errorf("proto %d: a reply with our seq and payload must match", tc.proto)
		}
		// the identifier is not part of the match: unprivileged sockets have it rewritten by the kernel
		rewritten, err := icmp.ParseMessage(tc.proto, echo(t, tc.reply, 42, payload))
		if err != nil {
			t.Fatal(err)
		}
		rewritten.Body.(*icmp.Echo).ID = 4242
		if !isEchoReply(tc.proto, wire(t, *rewritten), 42, payload) {
			t.Errorf("proto %d: a rewritten identifier must not break the match", tc.proto)
		}
	}
}

func TestIsEchoReplyRejectsForeignPackets(t *testing.T) {
	payload := []byte("0123456789abcdef0123456789abcdef")
	other := append([]byte(nil), payload...)
	other[0] ^= 0xff
	cases := map[string][]byte{
		"other sequence":   echo(t, ipv4.ICMPTypeEchoReply, 43, payload),
		"other payload":    echo(t, ipv4.ICMPTypeEchoReply, 42, other),
		"an echo request":  echo(t, ipv4.ICMPTypeEcho, 42, payload),
		"not an echo body": wire(t, icmp.Message{Type: ipv4.ICMPTypeDestinationUnreachable, Body: &icmp.DstUnreach{}}),
		"truncated packet": echo(t, ipv4.ICMPTypeEchoReply, 42, payload)[:6],
		"garbage":          []byte("not icmp at all"),
	}
	for name, b := range cases {
		if isEchoReply(protoICMP, b, 42, payload) {
			t.Errorf("%s must not be taken for our reply", name)
		}
	}
	// a v6 reply must not satisfy a v4 request and vice versa
	v6 := echo(t, ipv6.ICMPTypeEchoReply, 42, payload)
	if isEchoReply(protoICMP, v6, 42, payload) || !isEchoReply(protoICMPv6, v6, 42, payload) {
		t.Error("reply type must be checked against the address family")
	}
}

func TestRttMillis(t *testing.T) {
	for in, want := range map[time.Duration]int{
		0:                        1, // a reply never shows up as "no timing"
		100 * time.Microsecond:   1,
		time.Millisecond:         1,
		1500 * time.Microsecond:  2,
		12300 * time.Microsecond: 13,
	} {
		if got := rttMillis(in); got != want {
			t.Errorf("rttMillis(%v) = %d, want %d", in, got, want)
		}
	}
}

func TestGoPingProbeReportsUnresolvableHost(t *testing.T) {
	got := goPingProbe("no-such-host.invalid.")
	if !strings.Contains(got, "100% packet loss") || !strings.Contains(got, "无法解析主机") {
		t.Errorf("probe must report the loss and the reason, got %q", got)
	}
}
