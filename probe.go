package main

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"log"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Round is fogping's unit of data: every raw sample of one probe round.
// It stores the distribution, not an average: that is the reason the project exists.
type Round struct {
	T  int64     `json:"t"`           // unix seconds
	S  int       `json:"s"`           // sent
	R  int       `json:"r"`           // received
	MS []float64 `json:"ms"`          // RTT samples (milliseconds)
	B  bool      `json:"b,omitempty"` // flagged as a loss burst
	Z  float64   `json:"z,omitempty"` // robust z-score behind the flag (tooltip evidence)
	// E is set when the round could not be measured at all (DNS failed, no ICMP
	// socket, a module crashed). Such a round has S == 0: it says nothing about
	// the target, so it is not loss and is left out of every statistic.
	E string `json:"e,omitempty"`
	C int64  `json:"c,omitempty"` // TLS certificate expiry (unix), https rounds only
	// Ph is the HTTP phase breakdown (median of the round's answered probes,
	// or the last attempt when none answered). HTTP rounds only.
	Ph *HTTPPhases `json:"ph,omitempty"`
}

// HTTPPhases splits one HTTP probe's time the way a visitor feels it:
// name lookup, TCP connect, TLS handshake, waiting for the first byte
// after the request was written, and the whole probe. Failed names the
// stage that gave up ("dns", "tcp", "tls", "ttfb", "status", "keyword")
// when the probe did not count as received; empty means it answered.
type HTTPPhases struct {
	DNS    float64 `json:"dns_ms"`
	TCP    float64 `json:"tcp_ms"`
	TLS    float64 `json:"tls_ms"`
	TTFB   float64 `json:"ttfb_ms"`
	Total  float64 `json:"total_ms"`
	Failed string  `json:"failed,omitempty"`
}

// errText is a probe error as stored: one line, bounded.
func errText(err error) string {
	s := strings.Join(strings.Fields(err.Error()), " ")
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// probeParams works out a target's probe rhythm. Priority: explicit interval_sec >
// pace > global default. The fast pace also raises packets per round to 30, for a
// finer distribution: a link watched closely deserves the resolution.
func probeParams(t TargetCfg, p ProbeCfg) (interval time.Duration, packets int) {
	iv, pk := p.IntervalSec, p.Packets
	switch t.Pace {
	case "fast":
		iv, pk = 15, 30
	case "slow":
		iv = 300
	}
	if t.IntervalSec > 0 {
		iv = t.IntervalSec
	}
	return time.Duration(iv) * time.Second, pk
}

func probeLoop(t TargetCfg, p ProbeCfg, store *Store, det *Detector, stop chan struct{}) {
	pr, ok := proberFor(t.Type)
	if !ok {
		// Validation keeps unknown types out of the database; reaching this means
		// a prober went away (an external module removed). Write nothing rather
		// than rounds that look like measurements.
		log.Printf("[%s] no prober for type %q; not probing", t.Name, t.Type)
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-stop:
			cancel()
		case <-ctx.Done():
		}
	}()
	interval, packets := probeParams(t, p)
	gap := time.Duration(p.GapMs) * time.Millisecond
	timeout := time.Duration(p.TimeoutMs) * time.Millisecond
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		r, err := pr.round(ctx, t, packets, gap, timeout)
		if ctx.Err() != nil {
			return // stopped mid-round: a partial round must not be stored as a result
		}
		if err != nil {
			log.Printf("[%s] probe error: %v", t.Name, err)
			r = Round{T: time.Now().Unix(), E: errText(err)} // keeps the time axis gapless without claiming loss
		}
		r.B, r.Z = det.CheckBurst(t.Name, r) // verdict + z evidence, written with the round
		if err := store.Append(t.Name, r); err != nil {
			log.Printf("[%s] write error: %v", t.Name, err)
		}

		select {
		case <-stop:
			return
		case <-ticker.C:
		}
	}
}

// ---- ICMP: plain syscalls, no third-party dependency ----
// SOCK_DGRAM first (no root needed; sysctl ping_group_range must allow it),
// falling back to SOCK_RAW (needs root or cap_net_raw).

const icmpMagic = "fogpingv1!"

func icmpRound(ctx context.Context, host string, packets int, gap, timeout time.Duration) (Round, error) {
	r := Round{T: time.Now().Unix(), S: packets}
	ip, err := resolveIPv4(ctx, host)
	if err != nil {
		return r, err
	}
	if err := checkPublic(net.IP(ip[:])); err != nil {
		return r, err
	}

	fd, raw, err := icmpSocket()
	if err != nil {
		return r, fmt.Errorf("cannot open an ICMP socket (needs net.ipv4.ping_group_range or cap_net_raw, see README): %w", err)
	}
	defer syscall.Close(fd)

	id := os.Getpid() & 0xffff
	var nonce [4]byte
	rand.Read(nonce[:])
	dst := &syscall.SockaddrInet4{Addr: ip}

	sendAt := make([]time.Time, packets)
	got := make([]bool, packets)

	for i := 0; i < packets; i++ {
		if ctx.Err() != nil {
			return r, ctx.Err()
		}
		pkt := buildEcho(id, i, nonce)
		sendAt[i] = time.Now()
		if err := syscall.Sendto(fd, pkt, 0, dst); err != nil {
			continue // one failed send does not end the round
		}
		collect(ctx, fd, raw, id, nonce, sendAt, got, &r, time.Now().Add(gap), timeout)
	}
	// tail window: wait for the last packets in flight
	collect(ctx, fd, raw, id, nonce, sendAt, got, &r, time.Now().Add(timeout), timeout)
	return r, ctx.Err() // a round cut short by stop is not a measurement

}

func icmpSocket() (fd int, raw bool, err error) {
	// Close-on-exec, set under ForkLock as package net does: an external prober
	// started while this round is open must not inherit the socket. A raw one
	// (fogping running as root or with CAP_NET_RAW) would hand the plugin the
	// power to send and read any ICMP on the host.
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	fd, err = syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, syscall.IPPROTO_ICMP)
	if err == nil {
		syscall.CloseOnExec(fd)
		return fd, false, nil
	}
	fd, err = syscall.Socket(syscall.AF_INET, syscall.SOCK_RAW, syscall.IPPROTO_ICMP)
	if err == nil {
		syscall.CloseOnExec(fd)
	}
	return fd, true, err
}

func buildEcho(id, seq int, nonce [4]byte) []byte {
	p := make([]byte, 8+len(icmpMagic)+4)
	p[0] = 8 // echo request
	binary.BigEndian.PutUint16(p[4:6], uint16(id))
	binary.BigEndian.PutUint16(p[6:8], uint16(seq))
	copy(p[8:], icmpMagic)
	copy(p[8+len(icmpMagic):], nonce[:])
	cs := icmpChecksum(p)
	binary.BigEndian.PutUint16(p[2:4], cs)
	return p
}

// collect reads replies until the deadline and records an RTT for every seq not yet
// answered. Out-of-order and late replies are picked up by later windows, and each
// RTT is measured from its own sendAt, so nothing is distorted.
func collect(ctx context.Context, fd int, raw bool, id int, nonce [4]byte, sendAt []time.Time, got []bool, r *Round, deadline time.Time, timeout time.Duration) {
	buf := make([]byte, 1500)
	for {
		remain := time.Until(deadline)
		if remain <= 0 || ctx.Err() != nil {
			return
		}
		wait := remain
		if wait > 50*time.Millisecond {
			wait = 50 * time.Millisecond // 50ms steps, so it returns on time
		}
		if wait < time.Millisecond {
			wait = time.Millisecond
		}
		tv := syscall.NsecToTimeval(wait.Nanoseconds()) // portable: Timeval field types differ between linux and darwin
		syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &tv)
		n, _, err := syscall.Recvfrom(fd, buf, 0)
		now := time.Now()
		if err != nil {
			if err == syscall.EAGAIN || err == syscall.EWOULDBLOCK || err == syscall.EINTR {
				continue
			}
			return
		}
		pkt := buf[:n]
		if raw { // a raw socket includes the IP header: strip it
			var ok bool
			if pkt, ok = stripIPv4Header(pkt); !ok {
				continue
			}
		}
		if len(pkt) < 8+len(icmpMagic)+4 || pkt[0] != 0 { // echo replies only
			continue
		}
		// a raw socket receives every ICMP reply on the host; id+nonce keep concurrent targets apart
		if raw && int(binary.BigEndian.Uint16(pkt[4:6])) != id {
			continue
		}
		if string(pkt[8:8+len(icmpMagic)]) != icmpMagic ||
			string(pkt[8+len(icmpMagic):8+len(icmpMagic)+4]) != string(nonce[:]) {
			continue
		}
		seq := int(binary.BigEndian.Uint16(pkt[6:8]))
		if seq < 0 || seq >= len(sendAt) || got[seq] {
			continue
		}
		if now.Sub(sendAt[seq]) > timeout {
			continue // arrived after its own timeout: that packet is lost
		}
		got[seq] = true
		r.R++
		r.MS = append(r.MS, float64(now.Sub(sendAt[seq]).Microseconds())/1000.0)
	}
}

func icmpChecksum(b []byte) uint16 {
	var sum uint32
	for i := 0; i+1 < len(b); i += 2 {
		sum += uint32(b[i])<<8 | uint32(b[i+1])
	}
	if len(b)%2 == 1 {
		sum += uint32(b[len(b)-1]) << 8
	}
	for sum>>16 > 0 {
		sum = sum&0xffff + sum>>16
	}
	return ^uint16(sum)
}

func resolveIPv4(ctx context.Context, host string) ([4]byte, error) {
	var out [4]byte
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return out, err
	}
	for _, a := range ips {
		if v4 := a.IP.To4(); v4 != nil {
			copy(out[:], v4)
			return out, nil
		}
	}
	return out, fmt.Errorf("%s has no IPv4 address (only IPv4 is supported)", host)
}

// ---- TCP: connect time approximates the RTT ----
// Resolve once per round and dial the IP: Go doesn't cache DNS, so dialing a
// hostname would add a lookup to every sample and measure the resolver, not the link.

func tcpRound(ctx context.Context, host string, port, packets int, gap, timeout time.Duration) (Round, error) {
	r := Round{T: time.Now().Unix(), S: packets}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return r, err
	}
	if len(ips) == 0 {
		return r, fmt.Errorf("%s: no address", host)
	}
	if err := checkPublic(ips[0].IP); err != nil {
		return r, err
	}
	addr := net.JoinHostPort(ips[0].IP.String(), strconv.Itoa(port))
	d := net.Dialer{Timeout: timeout, Control: guardConnect} // the check is repeated on the connected address
	for i := 0; i < packets; i++ {
		if ctx.Err() != nil {
			return r, ctx.Err()
		}
		t0 := time.Now()
		c, err := d.DialContext(ctx, "tcp", addr)
		if err == nil {
			r.R++
			r.MS = append(r.MS, float64(time.Since(t0).Microseconds())/1000.0)
			c.Close()
		}
		if i < packets-1 {
			select {
			case <-time.After(gap):
			case <-ctx.Done():
				return r, ctx.Err()
			}
		}
	}
	return r, nil
}

// stripIPv4Header strips the IPv4 header from a raw socket packet.
// A valid IPv4 header is at least 20 bytes (IHL >= 5) and must leave payload bytes.
func stripIPv4Header(pkt []byte) ([]byte, bool) {
	if len(pkt) < 20 {
		return nil, false
	}
	ihl := int(pkt[0]&0x0f) * 4
	if ihl < 20 || len(pkt) <= ihl {
		return nil, false
	}
	return pkt[ihl:], true
}
