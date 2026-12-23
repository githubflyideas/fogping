package main

// The built-in HTTP(S) prober: time to first byte of a request.
//
// For each of `packets` probes it opens a NEW connection, sends one request and
// stops the clock when the response HEADERS arrive. That is DNS + TCP connect + TLS
// handshake + the server's own processing: the number a visitor feels. The body is
// never read. A probe counts as received when the status is acceptable.
//
// This file is also the reference for writing a prober in Go: it registers itself
// with the registry like any other and declares its options, so the editor form,
// validation, storage and the targets file all follow with no other change. The
// same code is built into pingping and vrf-ping, so one set of tests describes all
// three.

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const typeHTTP = "http"

// registerHTTP is called from prober.go's init, after icmp and tcp: the order of
// registration is the order the UI lists the types in, and Go would otherwise run
// init functions in file-name order.
func registerHTTP() {
	registerBuiltin(&prober{
		name:     typeHTTP,
		label:    "HTTP",
		usesPort: true,
		options: []optionSpec{
			{Key: "scheme", Label: "Scheme", Kind: optChoice, Choices: []string{"https", "http"}, Default: "https",
				Help: "https verifies the certificate; there is deliberately no option to switch that off"},
			{Key: "method", Label: "Method", Kind: optChoice, Choices: []string{"GET", "HEAD", "POST"}, Default: "GET"},
			{Key: "path", Label: "Path", Kind: optString, Default: "/", MaxLen: 200,
				Help: "Starts with /, for example /health. A query string is allowed: /ping?src=fogping"},
			{Key: "host_header", Label: "Host header", Kind: optString, MaxLen: 253,
				Help: "Ask for a different site on the same address (virtual hosting). Empty = the target's host."},
			{Key: "expect_status", Label: "Expected status", Kind: optInt, Min: 0, Max: 599, Default: 0,
				Help: "0 = any status below 400 counts as up. Otherwise only exactly this status does."},
			{Key: "keyword", Label: "Keyword in body", Kind: optString, MaxLen: 200,
				Help: "The reply body must contain this text, or the probe counts as loss. Empty = not checked."},
			{Key: "timeout_ms", Label: "Timeout (ms)", Kind: optInt, Min: 0, Max: 30000, Default: 0,
				Help: "0 = the normal probe timeout. Raise it for slow sites."},
			{Key: "follow_redirects", Label: "Follow redirects", Kind: optBool,
				Help: "Off: a 301 is the answer. On: follow up to 5 redirects and time the whole chain."},
			{Key: "headers", Label: "Request headers", Kind: optString, MaxLen: 2000, Multiline: true,
				Help: "One per line, Name: value. Sensitive values (Authorization, Cookie, API keys) are masked in the UI and exports."},
			{Key: "auth_user", Label: "Basic auth user", Kind: optString, MaxLen: 128,
				Help: "Sent as HTTP Basic authentication. Leave empty for none."},
			{Key: "auth_password", Label: "Basic auth password", Kind: optString, MaxLen: 256, Secret: true,
				Help: "Masked everywhere it is shown; leave the mask untouched to keep the stored password."},
		},
		validate: validateHTTP,
		round:    httpRound,
	})
}

// validateHTTP holds the rules only this prober knows. fogping checks the types
// and ranges the option specs declare; it cannot know that a path starts with "/".
func validateHTTP(t *TargetCfg) error {
	if err := splitPastedURL(t); err != nil {
		return err
	}
	// No port means the scheme's own: 443 for https, 80 for http.
	if t.Port == 0 {
		if t.OptString("scheme") == "http" {
			t.Port = 80
		} else {
			t.Port = 443
		}
	}
	if t.Port < 1 || t.Port > 65535 {
		return fmt.Errorf("http target needs a port 1-65535")
	}
	if !validURLHost(t.Host) {
		return fmt.Errorf("http host must be a hostname or an IP address")
	}
	if p := t.OptString("path"); !validURLPath(p) {
		return fmt.Errorf("option \"path\" must start with / and hold no spaces, # or control characters")
	}
	if t.OptString("keyword") != "" && t.OptString("method") == "HEAD" {
		return fmt.Errorf("option \"keyword\" needs a method that returns a body (GET or POST)")
	}
	if h := t.OptString("host_header"); h != "" && !validURLHost(h) {
		return fmt.Errorf("option \"host_header\" must be a hostname or an IP address")
	}
	return validateHTTPAuth(t)
}

// httpHeader is one parsed custom request header line.
type httpHeader struct{ name, value string }

// Headers fogping refuses in the custom list: each is owned by another
// field or by the transport, and a second source would fight it.
var reservedHTTPHeaders = map[string]string{
	"host":           "use the Host header option instead",
	"content-length": "fogping sends no request body to measure",
	"connection":     "every probe opens a fresh connection",
	"user-agent":     "fogping identifies itself as fogping-http/1",
}

// parseHTTPHeaders parses the headers option: one "Name: value" per line,
// blank lines ignored. Names must be HTTP tokens, values printable text.
func parseHTTPHeaders(raw string) ([]httpHeader, error) {
	var out []httpHeader
	for i, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		name, value, found := strings.Cut(line, ":")
		name, value = strings.TrimSpace(name), strings.TrimSpace(value)
		if !found || name == "" {
			return nil, fmt.Errorf("option \"headers\" line %d must look like \"Name: value\"", i+1)
		}
		if !validHeaderName(name) {
			return nil, fmt.Errorf("option \"headers\" line %d: %q is not a header name", i+1, name)
		}
		if why, bad := reservedHTTPHeaders[strings.ToLower(name)]; bad {
			return nil, fmt.Errorf("option \"headers\": %s is not allowed here (%s)", textproto.CanonicalMIMEHeaderKey(name), why)
		}
		if value == "" || len(value) > 1024 {
			return nil, fmt.Errorf("option \"headers\" line %d: value must be 1-1024 characters", i+1)
		}
		for _, r := range value {
			if r < ' ' || r == 0x7f {
				return nil, fmt.Errorf("option \"headers\" line %d: value must be printable text", i+1)
			}
		}
		out = append(out, httpHeader{textproto.CanonicalMIMEHeaderKey(name), value})
		if len(out) > 20 {
			return nil, fmt.Errorf("option \"headers\": at most 20 headers")
		}
	}
	return out, nil
}

func validHeaderName(name string) bool {
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case strings.ContainsRune("!#$%&'*+-.^_`|~", r):
		default:
			return false
		}
	}
	return name != ""
}

// sensitiveHeader reports whether a header's value is a credential: masked
// in API answers, exports and the editor, never logged.
func sensitiveHeader(name string) bool {
	n := strings.ToLower(name)
	switch n {
	case "authorization", "proxy-authorization", "cookie", "set-cookie":
		return true
	}
	// Compare with separators removed so spelling variants match alike:
	// X-API-Key, X-ApiKey and api_key are the same credential.
	compact := strings.NewReplacer("-", "", "_", "", ".", "").Replace(n)
	for _, marker := range []string{
		"token", "secret", "password", "passwd", "apikey",
		"accesskey", "session", "credential",
	} {
		if strings.Contains(compact, marker) {
			return true
		}
	}
	return false
}

// validateHTTPAuth checks the headers list and the Basic-auth pair,
// including that the two do not both try to set Authorization.
func validateHTTPAuth(t *TargetCfg) error {
	hdrs, err := parseHTTPHeaders(t.OptString("headers"))
	if err != nil {
		return err
	}
	user, pass := t.OptString("auth_user"), t.OptString("auth_password")
	if (user == "") != (pass == "") {
		return fmt.Errorf("options \"auth_user\" and \"auth_password\" must be set together")
	}
	if strings.Contains(user, ":") {
		return fmt.Errorf("option \"auth_user\" must not contain a colon")
	}
	if user != "" {
		for _, h := range hdrs {
			if strings.EqualFold(h.name, "Authorization") {
				return fmt.Errorf("set either Basic auth or an Authorization header, not both")
			}
		}
	}
	return nil
}

// splitPastedURL splits a URL pasted into the host field into scheme,
// host, port and path; a port in the URL wins over the port field.
func splitPastedURL(t *TargetCfg) error {
	// A pasted URL in the host field is split into its parts; a port in
	// the URL wins over the port field.
	if strings.Contains(t.Host, "://") {
		u, err := url.Parse(t.Host)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
			return fmt.Errorf("http host must be a hostname, an IP address or an http(s) URL")
		}
		if t.Options == nil {
			t.Options = map[string]any{}
		}
		t.Options["scheme"] = u.Scheme
		t.Host = u.Hostname()
		if u.Port() != "" {
			t.Port, _ = strconv.Atoi(u.Port())
		}
		if u.Path != "" && u.Path != "/" {
			path := u.Path
			if u.RawQuery != "" {
				path += "?" + u.RawQuery
			}
			t.Options["path"] = path
		}
	}
	return nil
}

// validURLPath: starts with "/", and every character is printable and not a space
// or "#". The path is split at "?" and the query part is placed into the URL as
// written (url.URL does not escape it), so what may appear in it has to be checked
// here: a space would corrupt the request line, and "#" would start a fragment that
// silently drops the rest. Control characters are refused by the options layer and
// again by net/http, but this prober does not rely on either.
func validURLPath(p string) bool {
	if !strings.HasPrefix(p, "/") {
		return false
	}
	for _, r := range p {
		if r <= ' ' || r == 0x7f || r == '#' {
			return false
		}
	}
	return true
}

// validURLHost is a WHITELIST: letters, digits, dot, hyphen, underscore, colon
// (IPv6). The host comes from a user, and the general host check only refuses
// spaces. A host such as "good.example/@evil.example" would, glued into a URL,
// make the probe talk to a DIFFERENT server. Whenever text becomes part of a
// structured string (URL, SQL, command line), check it against what it may be
// first; listing what is allowed is safer than listing what is dangerous.
func validURLHost(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	if strings.Contains(h, ":") {
		// Colon only inside a real IPv6 literal; "example.com:8080" is a
		// host:port glued into the host field and would probe nothing.
		ip := net.ParseIP(h)
		return ip != nil && strings.Contains(h, ":")
	}
	for _, r := range h {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '.', r == '-', r == '_', r == ':':
		default:
			return false
		}
	}
	return true
}

// httpURL builds the URL with net/url rather than by concatenation, so the path is
// escaped properly. net.JoinHostPort adds the brackets an IPv6 address needs.
func httpURL(t TargetCfg) string {
	u := url.URL{Scheme: t.OptString("scheme"), Host: net.JoinHostPort(t.Host, fmt.Sprint(t.Port))}
	// The path may carry a query string: split it ourselves instead of letting
	// url.URL escape the "?".
	if p, q, found := strings.Cut(t.OptString("path"), "?"); found {
		u.Path, u.RawQuery = p, q
	} else {
		u.Path = p
	}
	return u.String()
}

// httpStatusOK decides whether a status means "the service answered properly".
func httpStatusOK(got, expect int) bool {
	if expect == 0 {
		return got < 400
	}
	return got == expect
}

// httpRound sends `packets` requests, `gap` apart. A request that fails, times out
// or returns an unacceptable status has no sample: that is what packet loss IS to
// fogping. A 500 counts as loss because the service is not working, although the
// network is fine.
// httpHostHeaderName extracts the hostname (without optional port or IPv6
// brackets) from a host_header value for TLS SNI and certificate verification.
func httpHostHeaderName(h string) string {
	if host, _, err := net.SplitHostPort(h); err == nil {
		return host
	}
	return strings.Trim(h, "[]")
}

func httpTransport(t TargetCfg, timeout time.Duration) *http.Transport {
	dialer := &net.Dialer{Timeout: timeout, Control: guardConnect}
	tr := &http.Transport{
		// Every probe opens a fresh connection. With reuse, probes 2..N would
		// skip DNS, TCP and TLS and measure only the server: a much smaller
		// number than probe 1.
		DisableKeepAlives: true,
		// In public-only mode every connection, redirects included, is checked
		// on the address actually connected to (see publiconly.go).
		DialContext:     dialer.DialContext,
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}, // certificates ARE verified
		Proxy:           nil,                                       // never a proxy taken from the environment
		// A server chooses how much it sends before the body. Bound it: the default is
		// 1 MB per probe, from a machine we do not control.
		MaxResponseHeaderBytes: 64 << 10,
	}
	if sniHost := httpHostHeaderName(t.OptString("host_header")); sniHost != "" {
		// Virtual hosting over HTTPS needs SNI and certificate hostname checks
		// to use host_header for the initial target, while redirects to other
		// addresses still verify against the redirect's own host.
		initialAddr := net.JoinHostPort(t.Host, strconv.Itoa(t.Port))
		tr.DialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			serverName := sniHost
			if !strings.EqualFold(addr, initialAddr) {
				if h, _, err := net.SplitHostPort(addr); err == nil {
					serverName = h
				}
			}
			cfg := tr.TLSClientConfig.Clone()
			cfg.ServerName = serverName
			return (&tls.Dialer{NetDialer: dialer, Config: cfg}).DialContext(ctx, network, addr)
		}
	}
	return tr
}

// stripSensitiveOnRedirect removes credential headers when a redirect changes
// host or drops from https to http. Go's net/http strips Authorization and
// Cookie on cross-domain redirects, but leaves custom keys like X-API-Key.
func stripSensitiveOnRedirect(req *http.Request, via []*http.Request) {
	if len(via) == 0 || req.URL == nil {
		return
	}
	prev := via[len(via)-1].URL
	first := via[0].URL
	crossHost := (first != nil && !strings.EqualFold(req.URL.Host, first.Host)) ||
		(prev != nil && !strings.EqualFold(req.URL.Host, prev.Host))
	downgrade := (first != nil && strings.EqualFold(first.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https")) ||
		(prev != nil && strings.EqualFold(prev.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https"))
	if !crossHost && !downgrade {
		return
	}
	for k := range req.Header {
		if sensitiveHeader(k) {
			req.Header.Del(k)
		}
	}
}

func httpRound(ctx context.Context, t TargetCfg, packets int, gap, timeout time.Duration) (Round, error) {
	r := Round{T: time.Now().Unix(), S: packets}
	follow := t.OptBool("follow_redirects")
	if ms := t.OptInt("timeout_ms"); ms > 0 {
		timeout = time.Duration(ms) * time.Millisecond
	}
	client := &http.Client{
		Timeout:   timeout,
		Transport: httpTransport(t, timeout),
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if !follow {
				return http.ErrUseLastResponse // the redirect itself is the answer
			}
			if len(via) >= 5 {
				return errors.New("stopped after 5 redirects")
			}
			stripSensitiveOnRedirect(req, via)
			return nil
		},
	}
	target, expect := httpURL(t), t.OptInt("expect_status")
	var answered []HTTPPhases
	var lastPh *HTTPPhases
	for i := 0; i < packets; i++ {
		if i > 0 {
			select {
			case <-time.After(gap):
			case <-ctx.Done():
				return r, ctx.Err()
			}
		}
		ms, ok, certExp, ph, err := httpOnce(ctx, client, t, target, expect)
		if certExp > 0 {
			r.C = certExp
		}
		if ph != nil {
			lastPh = ph
		}
		if ok && ph != nil {
			answered = append(answered, *ph)
		}
		if ok {
			r.R++
			r.MS = append(r.MS, ms)
		} else if ferr := httpProbeError(ctx, t, err); ferr != nil {
			return r, ferr
		}
	}
	// The round's breakdown: the median answered probe, or the last
	// attempt (with its failed stage) when nothing answered.
	if len(answered) > 0 {
		r.Ph = medianPhases(answered)
	} else {
		r.Ph = lastPh
	}
	return r, nil
}

// httpProbeError separates "could not even try" (stopped, refused by
// public-only mode, unresolvable name) from plain loss: the former ends
// the round as a probe error, the latter returns nil and counts as loss.
func httpProbeError(ctx context.Context, t TargetCfg, err error) error {
	var dns *net.DNSError
	switch {
	case ctx.Err() != nil:
		return ctx.Err() // stopped mid-round: the caller drops the round
	case errors.Is(err, errNotPublic):
		return err
	case errors.As(err, &dns):
		// A name that does not resolve says nothing about the service.
		return fmt.Errorf("cannot resolve %s: %v", t.Host, dns.Err)
	}
	return nil
}

// medianPhases takes the per-stage median across a round's answered probes.
func medianPhases(list []HTTPPhases) *HTTPPhases {
	med := func(get func(HTTPPhases) float64) float64 {
		vals := make([]float64, len(list))
		for i, ph := range list {
			vals[i] = get(ph)
		}
		return median(vals)
	}
	return &HTTPPhases{
		DNS:   round2(med(func(ph HTTPPhases) float64 { return ph.DNS })),
		TCP:   round2(med(func(ph HTTPPhases) float64 { return ph.TCP })),
		TLS:   round2(med(func(ph HTTPPhases) float64 { return ph.TLS })),
		TTFB:  round2(med(func(ph HTTPPhases) float64 { return ph.TTFB })),
		Total: round2(med(func(ph HTTPPhases) float64 { return ph.Total })),
	}
}

// phaseTrace accumulates httptrace stage durations across redirects: each
// hop's DNS/TCP/TLS/wait adds into the same buckets.
type phaseTrace struct {
	ph                 HTTPPhases
	dnsStart, tcpStart time.Time
	tlsStart, wroteAt  time.Time
	sawDNS, sawTCP     bool
	sawTLS, sawWrote   bool
	gotFirstByte       bool
}

func (tr *phaseTrace) trace() *httptrace.ClientTrace {
	add := func(dst *float64, start time.Time) {
		if !start.IsZero() {
			*dst += float64(time.Since(start).Microseconds()) / 1000.0
		}
	}
	return &httptrace.ClientTrace{
		DNSStart: func(httptrace.DNSStartInfo) { tr.dnsStart, tr.sawDNS = time.Now(), true },
		DNSDone: func(info httptrace.DNSDoneInfo) {
			add(&tr.ph.DNS, tr.dnsStart)
			tr.dnsStart = time.Time{}
			if info.Err != nil {
				tr.ph.Failed = "dns"
			}
		},
		ConnectStart: func(_, _ string) { tr.tcpStart, tr.sawTCP = time.Now(), true },
		ConnectDone: func(_, _ string, err error) {
			add(&tr.ph.TCP, tr.tcpStart)
			tr.tcpStart = time.Time{}
			if err != nil && tr.ph.Failed == "" {
				tr.ph.Failed = "tcp"
			}
		},
		TLSHandshakeStart: func() { tr.tlsStart, tr.sawTLS = time.Now(), true },
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			add(&tr.ph.TLS, tr.tlsStart)
			tr.tlsStart = time.Time{}
			if err != nil && tr.ph.Failed == "" {
				tr.ph.Failed = "tls"
			}
		},
		WroteRequest: func(httptrace.WroteRequestInfo) { tr.wroteAt, tr.sawWrote = time.Now(), true },
		GotFirstResponseByte: func() {
			add(&tr.ph.TTFB, tr.wroteAt)
			tr.wroteAt = time.Time{}
			tr.gotFirstByte = true
		},
	}
}

// finish closes any stage still open at failure time and names the stage
// that gave up when the trace could not.
func (tr *phaseTrace) finish(total float64, err error) *HTTPPhases {
	now := time.Now()
	closeStage := func(dst *float64, start time.Time) {
		if !start.IsZero() {
			*dst += float64(now.Sub(start).Microseconds()) / 1000.0
		}
	}
	closeStage(&tr.ph.DNS, tr.dnsStart)
	closeStage(&tr.ph.TCP, tr.tcpStart)
	closeStage(&tr.ph.TLS, tr.tlsStart)
	if err != nil && tr.ph.Failed == "" {
		switch {
		case !tr.sawTCP && !tr.sawTLS && !tr.sawWrote:
			tr.ph.Failed = "dns"
		case tr.sawTLS && !tr.sawWrote:
			tr.ph.Failed = "tls"
		case !tr.sawWrote:
			tr.ph.Failed = "tcp"
		default:
			tr.ph.Failed = "ttfb"
			closeStage(&tr.ph.TTFB, tr.wroteAt)
		}
	}
	tr.ph.DNS, tr.ph.TCP = round2(tr.ph.DNS), round2(tr.ph.TCP)
	tr.ph.TLS, tr.ph.TTFB = round2(tr.ph.TLS), round2(tr.ph.TTFB)
	tr.ph.Total = round2(total)
	return &tr.ph
}

// httpOnce performs one request. ok means the probe was answered acceptably; err is
// the transport error when it was not, so the caller can tell "the network did not
// answer" (loss) from "we could not even try" (a probe error).
func httpOnce(ctx context.Context, client *http.Client, t TargetCfg, target string, expect int) (ms float64, ok bool, certExp int64, ph *HTTPPhases, err error) {
	tr := &phaseTrace{}
	ctx = httptrace.WithClientTrace(ctx, tr.trace())
	req, err := http.NewRequestWithContext(ctx, t.OptString("method"), target, nil)
	if err != nil {
		return 0, false, 0, nil, err // could not even try: a probe error, not loss
	}
	if h := t.OptString("host_header"); h != "" {
		req.Host = h // the Host header is a field of the request, not a header map entry
	}
	req.Header.Set("User-Agent", "fogping-http/1")
	if hdrs, herr := parseHTTPHeaders(t.OptString("headers")); herr == nil {
		for _, h := range hdrs {
			req.Header.Add(h.name, h.value)
		}
	}
	if user := t.OptString("auth_user"); user != "" {
		req.SetBasicAuth(user, t.OptString("auth_password"))
	}
	start := time.Now()
	resp, err := client.Do(req) // returns as soon as the headers are in
	elapsed := time.Since(start)
	total := float64(elapsed.Microseconds()) / 1000.0
	if err != nil {
		return 0, false, 0, tr.finish(total, err), err
	}
	defer resp.Body.Close()
	if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
		certExp = resp.TLS.PeerCertificates[0].NotAfter.Unix()
	}
	if !httpStatusOK(resp.StatusCode, expect) {
		ph = tr.finish(total, nil)
		ph.Failed = "status"
		return 0, false, certExp, ph, nil
	}
	// The body is read only for a keyword check, and only the first
	// 256 KB: draining a large download would cost time and bandwidth.
	if kw := t.OptString("keyword"); kw != "" {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
		if !strings.Contains(string(body), kw) {
			ph = tr.finish(total, nil)
			ph.Failed = "keyword"
			return 0, false, certExp, ph, nil
		}
	}
	return total, true, certExp, tr.finish(total, nil), nil
}
