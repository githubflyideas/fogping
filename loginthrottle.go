package main

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// loginThrottle locks a client out of /api/login after repeated wrong passwords.
//
// It is keyed by the client's address (RemoteAddr; X-Forwarded-For only from a
// proxy named by --trusted-proxy, since the client writes the header itself), not by account name, so an attacker can lock out only
// their own address and never the operator. IPv6 clients are keyed by their /64,
// because one host usually holds the whole prefix and could otherwise rotate
// through it.
//
// The first loginFreeFails wrong passwords cost only the fixed one-second delay.
// Each one after that locks the address for loginBaseLock, doubling per further
// failure up to loginMaxLock. While the lock holds, even the right password is
// refused with 429: a lock that let the right guess through would only slow the
// guessing down, not stop it from landing. A correct login clears the record, and
// an address that stays quiet for loginForget starts over.
//
// Only one attempt per address is evaluated at a time. Without that, a client could
// fire a thousand guesses in parallel and every one would pass the lock check
// before the first failure was counted.
const (
	loginFreeFails = 5
	loginBaseLock  = 30 * time.Second
	loginMaxLock   = 15 * time.Minute
	loginForget    = time.Hour
	loginMaxKeys   = 4096 // tracked addresses before idle ones are pruned
)

type loginThrottle struct {
	mu  sync.Mutex
	m   map[string]*loginRecord
	now func() time.Time // tests move the clock
}

type loginRecord struct {
	fails int
	until time.Time // locked until
	last  time.Time // last activity
	busy  bool      // an attempt from this address is being evaluated
}

func newLoginThrottle() *loginThrottle {
	return &loginThrottle{m: map[string]*loginRecord{}, now: time.Now}
}

// trustedProxies are the proxies (--trusted-proxy) whose X-Forwarded-For is
// believed. Empty by default: the header is then never read, so nobody can
// pick the address they are charged to.
var trustedProxies atomic.Pointer[[]netip.Prefix]

// parseTrustedProxies reads a comma-separated list of CIDRs or single addresses.
func parseTrustedProxies(list string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, f := range strings.Split(list, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if p, err := netip.ParsePrefix(f); err == nil {
			out = append(out, p.Masked())
			continue
		}
		a, err := netip.ParseAddr(f)
		if err != nil {
			return nil, fmt.Errorf("--trusted-proxy: %q is not an address or a CIDR range", f)
		}
		out = append(out, netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()))
	}
	return out, nil
}

func isTrustedProxy(host string) bool {
	ps := trustedProxies.Load()
	if ps == nil {
		return false
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	a = a.Unmap()
	for _, p := range *ps {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// clientHost is the address a request really comes from: its peer, unless the
// peer is a trusted proxy, in which case the nearest address in X-Forwarded-For
// that is not itself a trusted proxy (read from the right, where the proxies we
// trust appended theirs; what a client wrote further left is not believed).
func clientHost(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if !isTrustedProxy(host) {
		return host
	}
	parts := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(parts) - 1; i >= 0; i-- {
		h := strings.TrimSpace(parts[i])
		if _, err := netip.ParseAddr(h); err != nil {
			return host // malformed: charge the proxy rather than guess
		}
		if !isTrustedProxy(h) {
			return h
		}
	}
	return host
}

// loginClientKey is the address a login attempt is charged to.
func loginClientKey(r *http.Request) string {
	host := clientHost(r)
	ip := net.ParseIP(host)
	switch {
	case ip == nil:
		return host
	case ip.To4() != nil:
		return ip.To4().String() // also folds ::ffff:a.b.c.d into a.b.c.d
	default:
		return ip.Mask(net.CIDRMask(64, 128)).String() + "/64"
	}
}

// begin reserves the address for one attempt. When it returns false the caller
// must refuse the request (429) and tell the client to wait the returned time.
func (l *loginThrottle) begin(key string) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	rec, ok := l.m[key]
	if ok && !rec.busy && now.Sub(rec.last) > loginForget && !now.Before(rec.until) {
		delete(l.m, key)
		ok = false
	}
	if !ok {
		if len(l.m) >= loginMaxKeys {
			l.prune(now)
		}
		rec = &loginRecord{}
		l.m[key] = rec
	}
	if d := rec.until.Sub(now); d > 0 {
		return d, false
	}
	if rec.busy {
		return time.Second, false
	}
	rec.busy = true
	rec.last = now
	return 0, true
}

// fail ends an attempt with a wrong password and returns the lock it started,
// or 0 while the address is still within its free failures.
func (l *loginThrottle) fail(key string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	rec, ok := l.m[key]
	if !ok {
		rec = &loginRecord{}
		l.m[key] = rec
	}
	rec.busy = false
	rec.fails++
	rec.last = now
	over := rec.fails - loginFreeFails
	if over <= 0 {
		return 0
	}
	d := loginBaseLock
	for i := 1; i < over && d < loginMaxLock; i++ {
		d *= 2
	}
	if d > loginMaxLock {
		d = loginMaxLock
	}
	rec.until = now.Add(d)
	return d
}

// success ends an attempt with the right password and forgets the address.
func (l *loginThrottle) success(key string) {
	l.mu.Lock()
	delete(l.m, key)
	l.mu.Unlock()
}

// release ends an attempt that was never judged (a malformed request), without
// counting it either way.
func (l *loginThrottle) release(key string) {
	l.mu.Lock()
	if rec, ok := l.m[key]; ok {
		rec.busy = false
		if rec.fails == 0 {
			delete(l.m, key)
		}
	}
	l.mu.Unlock()
}

// prune drops idle addresses, then, if the table is still full, every address
// that is neither locked nor mid-attempt. Locked addresses are never dropped, so
// flooding the table cannot be used to clear a lock. Called with l.mu held.
func (l *loginThrottle) prune(now time.Time) {
	for k, rec := range l.m {
		if !rec.busy && now.Sub(rec.last) > loginForget && !now.Before(rec.until) {
			delete(l.m, k)
		}
	}
	if len(l.m) < loginMaxKeys {
		return
	}
	for k, rec := range l.m {
		if !rec.busy && !now.Before(rec.until) {
			delete(l.m, k)
		}
	}
}

// retryAfter is the Retry-After header value for a wait, rounded up to whole
// seconds.
func retryAfter(d time.Duration) string {
	s := int((d + time.Second - 1) / time.Second)
	if s < 1 {
		s = 1
	}
	return strconv.Itoa(s)
}
