package main

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed static/index.html static/login.html
var staticFS embed.FS

// loginFailDelay is paid by every wrong password before the answer goes out.
// Tests shorten it.
var loginFailDelay = time.Second

// sessions: in-memory, so a restart logs everyone out — acceptable and simple
// for a single-binary tool. Auth exists only when users are passed on the CLI.
type sessionEntry struct {
	user   string
	role   string
	source string
	// pwHash is the account's password hash when the session was issued
	// (local and synced accounts). sessionOf compares it on every
	// request, so a password change — here, or on the cluster leader
	// and synced down — ends the session at its next request.
	pwHash string
	exp    time.Time
}

type sessions struct {
	mu sync.Mutex
	m  map[string]sessionEntry
}

// maxSessions bounds the table: a script that signs in again and again without
// signing out cannot grow it past this.
const maxSessions = 1024

func (s *sessions) issue(user, role, source, pwHash string) string {
	b := make([]byte, 16)
	rand.Read(b)
	tok := hex.EncodeToString(b)
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, ent := range s.m { // drop the dead ones while here
		if now.After(ent.exp) {
			delete(s.m, k)
		}
	}
	for len(s.m) >= maxSessions { // still full: the one nearest its end goes
		oldK, oldT := "", time.Time{}
		for k, ent := range s.m {
			if oldK == "" || ent.exp.Before(oldT) {
				oldK, oldT = k, ent.exp
			}
		}
		delete(s.m, oldK)
	}
	s.m[tok] = sessionEntry{user: user, role: role, source: source, pwHash: pwHash, exp: now.Add(7 * 24 * time.Hour)}
	return tok
}

func (s *sessions) get(tok string) (sessionEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ent, ok := s.m[tok]
	if !ok || time.Now().After(ent.exp) {
		delete(s.m, tok)
		return sessionEntry{}, false
	}
	return ent, true
}

// revoke ends a session server-side, so a copied cookie stops working at logout
// rather than when it expires a week later.
func (s *sessions) revoke(tok string) {
	s.mu.Lock()
	delete(s.m, tok)
	s.mu.Unlock()
}

// updatePwHash rebinds one session to a new password hash: the session
// that just changed its own password stays signed in, the others do not.
func (s *sessions) updatePwHash(tok, pwHash string) {
	s.mu.Lock()
	if ent, ok := s.m[tok]; ok {
		ent.pwHash = pwHash
		s.m[tok] = ent
	}
	s.mu.Unlock()
}

func (s *sessions) revokeUser(user string) {
	s.revokeUserExcept(user, "")
}

func (s *sessions) revokeUserExcept(user, keepTok string) {
	s.mu.Lock()
	for k, ent := range s.m {
		if ent.user == user && k != keepTok {
			delete(s.m, k)
		}
	}
	s.mu.Unlock()
}

// newWebServer builds the HTTP server. The timeouts bound how long a client
// that sends its request slowly, or reads the answer slowly, can hold a
// connection; none of the answers is a stream, so they are generous.
func newWebServer(cfg *Config, store *Store, run *Runner, users map[string]string) *http.Server {
	return &http.Server{
		Addr:              cfg.Listen,
		Handler:           newMux(cfg, store, run, users),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
}

// webApp holds what the HTTP handlers share. newMux only wires routes; each
// area of the API registers its own, so no single function grows past a
// screenful.
type webApp struct {
	cfg       *Config
	store     *Store
	run       *Runner
	users     map[string]string
	userStore *UserStore
	sess      *sessions
	throttle  *loginThrottle
	// join, config and report throttles are kept separate so unauthenticated
	// join guesses cannot lock out legitimate followers polling for config,
	// and a broken report sender cannot lock out either of the others.
	joinThrottle   *loginThrottle
	configThrottle *loginThrottle
	reportThrottle *loginThrottle
	reportRate     *nodeRate
}

func newMux(cfg *Config, store *Store, run *Runner, users map[string]string) http.Handler {
	return securityHeaders(apiRules(buildMux(cfg, store, run, users)))
}

// buildMux is newMux without the outer wrappers, so tests can ask the router
// which pattern serves a request.
func buildMux(cfg *Config, store *Store, run *Runner, users map[string]string) *http.ServeMux {
	us := cfg.Users
	if us == nil {
		us = newMemoryUserStore()
	}
	a := &webApp{cfg: cfg, store: store, run: run, users: users, userStore: us,
		sess: &sessions{m: map[string]sessionEntry{}}, throttle: newLoginThrottle(),
		joinThrottle: newLoginThrottle(), configThrottle: newLoginThrottle(), reportThrottle: newLoginThrottle(), reportRate: newNodeRate()}
	mux := http.NewServeMux()
	a.registerPages(mux)
	a.registerAuth(mux)
	a.registerUsers(mux)
	a.registerInfo(mux)
	a.registerTargets(mux)
	mux.HandleFunc("GET /api/series", a.guard(a.handleSeries))
	mux.HandleFunc("GET /api/series/peers", a.guard(a.handleSeriesPeers))
	mux.HandleFunc("GET /api/summary", a.guard(a.handleSummary))
	mux.HandleFunc("GET /api/sites", a.guard(a.handleSites))
	a.registerCluster(mux)
	a.registerRegistration(mux)
	registerStats(mux, cfg.StatsToken, store, run)
	return mux
}

func (a *webApp) authRequired() bool {
	return len(a.users) > 0 || a.userStore.HasUsers()
}

func (a *webApp) canEdit() bool {
	return canEdit(a.authRequired(), a.cfg.LocalOnly)
}

func (a *webApp) sessionOf(r *http.Request) (sessionEntry, bool) {
	if !a.authRequired() {
		return sessionEntry{role: roleAdmin}, true
	}
	c, err := r.Cookie("fogping_session")
	if err != nil {
		return sessionEntry{}, false
	}
	ent, ok := a.sess.get(c.Value)
	if !ok {
		return sessionEntry{}, false
	}
	if ent.source == userSourceLocal || ent.source == userSourceSynced {
		u, exists := a.userStore.Get(ent.user)
		if !exists || (ent.pwHash != "" && ent.pwHash != u.PasswordHash) {
			// Deleted, or the password changed (on the leader, for a
			// synced account, once the change has synced down).
			a.sess.revoke(c.Value)
			return sessionEntry{}, false
		}
		if u.Role == roleReadonly && !a.readonlyAllowed() {
			// Registration lapsed: read-only accounts keep their data
			// but cannot stay signed in.
			a.sess.revoke(c.Value)
			return sessionEntry{}, false
		}
		ent.role = u.Role
		if a.userStore.IsSynced() {
			ent.source = userSourceSynced
		} else if ent.source == userSourceSynced {
			ent.source = userSourceLocal
		}
	}
	return ent, true
}

func (a *webApp) authed(r *http.Request) bool {
	_, ok := a.sessionOf(r)
	return ok
}

func (a *webApp) guard(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.authRequired() && !a.hostOK(r.Host) {
			// No login: a DNS-rebinding page must not read either.
			jsonErr(w, http.StatusForbidden, hostRefusal(r.Host))
			return
		}
		if !a.authed(r) {
			jsonErr(w, http.StatusUnauthorized, "sign in first")
			return
		}
		t0 := time.Now()
		h(w, r)
		if d := time.Since(t0); d > time.Second {
			log.Printf("slow request: %s %s took %v", r.URL.Path, r.URL.RawQuery, d)
		}
	}
}

// page serves one embedded HTML file with a CSP that allows its own inline
// scripts by hash.
func page(name string) http.HandlerFunc {
	b, _ := staticFS.ReadFile("static/" + name)
	csp := pageCSP(b)
	var gz bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&gz, gzip.BestCompression)
	zw.Write(b)
	zw.Close()
	gzb := gz.Bytes()
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", csp)
		w.Header().Add("Vary", "Accept-Encoding")
		if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			w.Header().Set("Content-Encoding", "gzip")
			w.Write(gzb)
			return
		}
		w.Write(b)
	}
}

func (a *webApp) registerPages(mux *http.ServeMux) {
	index := page("index.html")
	// Pages are bound to GET like every endpoint, so the router itself can tell a
	// wrong method (405) from a wrong path (404) — a catch-all "/" would answer
	// every request it does not recognise with 404, API calls included.
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		if !a.authed(r) {
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		index(w, r)
	})
	mux.HandleFunc("GET /login", page("login.html"))
}

func (a *webApp) registerAuth(mux *http.ServeMux) {
	// login: constant-time compare, 1s delay on failure, and a per-address lockout
	// after repeated failures (see loginthrottle.go).
	mux.HandleFunc("POST /api/login", a.handleLogin)
	mux.HandleFunc("POST /api/logout", a.handleLogout)
}

func (a *webApp) handleLogin(w http.ResponseWriter, r *http.Request) {
	// Before the throttle: this refuses a request that carries no credentials at
	// all, so it must not take the address's one login slot (begin) or count as
	// a guess.
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		jsonErr(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
		return
	}
	// The body is read before the address's one login slot (begin) is taken, and
	// under a short deadline: a client that sends it slowly must not hold the
	// slot, and with it everyone behind the same address, while it dawdles.
	http.NewResponseController(w).SetReadDeadline(time.Now().Add(loginBodyWait))
	var body struct{ User, Pass string }
	readErr := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body)
	key := loginClientKey(r)
	if wait, ok := a.throttle.begin(key); !ok {
		w.Header().Set("Retry-After", retryAfter(wait))
		jsonErr(w, http.StatusTooManyRequests, "too many failed logins, try again later")
		return
	}
	if readErr != nil {
		var tooBig *http.MaxBytesError
		if errors.As(readErr, &tooBig) {
			a.throttle.fail(key) // release the slot taken by begin; junk of this size is abuse, so it counts
			jsonErr(w, http.StatusRequestEntityTooLarge, "request body is too large")
			return
		}
		// Anything else unreadable fails like a wrong password, so the
		// throttle counts it. It carries no usable credentials, so it does
		// not pay the PBKDF2 cost a real guess pays: that cost exists to
		// hide which accounts exist, and a malformed body learns nothing
		// either way. Skipping it also keeps a trickling body cut off at
		// the read deadline above.
		a.loginFailed(w, r, key, body.User)
		return
	}
	role, source, pwHash, ok := a.checkPassword(body.User, body.Pass)
	if !ok {
		a.loginFailed(w, r, key, body.User)
		return
	}
	a.throttle.success(key)
	http.SetCookie(w, &http.Cookie{Name: "fogping_session", Value: a.sess.issue(body.User, role, source, pwHash),
		Path: "/", HttpOnly: true, Secure: viaTLS(r), MaxAge: 7 * 24 * 3600, SameSite: http.SameSiteLaxMode})
	writeJSON(w, map[string]bool{"ok": true})
}

func (a *webApp) checkPassword(user, pass string) (role, source, pwHash string, ok bool) {
	if !a.authRequired() {
		return "", "", "", false
	}
	// Command-line accounts (user=/passwd=) are this host's own: they are
	// never synced to or from a cluster, and one shadows a synced account
	// of the same name here, as a local emergency login.
	if want, exists := a.users[user]; exists {
		if subtle.ConstantTimeCompare([]byte(pass), []byte(want)) == 1 {
			return roleAdmin, userSourceCLI, "", true
		}
		// A wrong CLI password pays the same PBKDF2 cost as a wrong
		// users.json password, so timing does not say which kind of
		// account (or whether any account) the name belongs to.
		verifyPassword(pass, dummyPBKDF2Hash)
		return "", "", "", false
	}
	if u, exists := a.userStore.Get(user); exists {
		if verifyPassword(pass, u.PasswordHash) && (u.Role != roleReadonly || a.readonlyAllowed()) {
			source = userSourceLocal
			if a.userStore.IsSynced() {
				source = userSourceSynced
			}
			return u.Role, source, u.PasswordHash, true
		}
		return "", "", "", false
	}
	// Unknown user: run a dummy PBKDF2 verification to align response timing.
	verifyPassword(pass, dummyPBKDF2Hash)
	return "", "", "", false
}

func (a *webApp) loginFailed(w http.ResponseWriter, r *http.Request, key, user string) {
	time.Sleep(loginFailDelay)
	if lock := a.throttle.fail(key); lock > 0 {
		log.Printf("web login failed for %q from %s; address locked for %v", user, r.RemoteAddr, lock)
	} else {
		log.Printf("web login failed for %q from %s", user, r.RemoteAddr)
	}
	jsonErr(w, http.StatusUnauthorized, "wrong username or password")
}

func (a *webApp) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie("fogping_session"); err == nil {
		a.sess.revoke(c.Value) // otherwise the token stays valid until it expires
	}
	http.SetCookie(w, &http.Cookie{Name: "fogping_session", Value: "", Path: "/", MaxAge: -1})
	writeJSON(w, map[string]bool{"ok": true})
}

func (a *webApp) registerInfo(mux *http.ServeMux) {
	// version is public (it is in every release download anyway); the instance's
	// settings are not, once a login is configured.
	mux.HandleFunc("GET /api/version", func(w http.ResponseWriter, r *http.Request) {
		sess, ok := a.sessionOf(r)
		if !ok {
			writeJSON(w, map[string]any{"version": version})
			return
		}
		resp := map[string]any{
			"version":         version,
			"retention_days":  a.cfg.RetentionDays,
			"hot_days":        a.cfg.HotDays, // raw-sample days: the compare overlay asks for hourly rows beyond this
			"editable":        a.canEdit() && sess.role == roleAdmin,
			"auth_required":   a.authRequired(),
			"user":            sess.user,
			"role":            sess.role,
			"user_source":     sess.source,
			"accounts_synced": a.userStore.IsSynced(),
		}
		if c := a.cfg.cluster(); c != nil {
			resp["cluster_role"] = c.Role
			if c.Role == roleFollower {
				resp["managed_on_leader"] = true
				resp["leader"] = c.file.Leader
			}
		} else {
			resp["cluster_role"] = "standalone"
		}
		writeJSON(w, resp)
	})
	mux.HandleFunc("GET /api/probe-types", a.guard(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, probeTypes())
	}))
	// Plugin state for the UI: on or off, loaded, refused with reasons,
	// installed on disk, and the official set (external.go).
	mux.HandleFunc("GET /api/plugins", a.guard(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, currentPluginStatus())
	}))
}

// targetItem is one row of GET /api/targets.
type targetItem struct {
	ID          int64          `json:"id"`
	UID         string         `json:"uid"`
	Name        string         `json:"name"`
	Group       string         `json:"group,omitempty"`
	Type        string         `json:"type"`
	Host        string         `json:"host"`
	Port        int            `json:"port"`
	Addr        string         `json:"addr"`
	IntervalSec int            `json:"interval_sec"` // effective
	IntervalSet int            `json:"interval_set"` // explicit override, 0 = from pace
	Pace        string         `json:"pace"`
	Options     map[string]any `json:"options,omitempty"`
	Origin      string         `json:"origin"`
	Down        bool           `json:"down"`
	ProbeError  string         `json:"probe_error,omitempty"` // why the latest round could not be measured
	Last1h      Stats          `json:"last_1h"`
	Last24h     Stats          `json:"last_24h"`
}

func (a *webApp) handleTargets(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	out := []targetItem{}
	for _, t := range a.run.Targets() {
		out = append(out, a.targetItem(t, now))
	}
	writeJSON(w, out)
}

func (a *webApp) targetItem(t TargetCfg, now time.Time) targetItem {
	iv, _ := probeParams(t, a.cfg.Probe)
	pace := t.Pace
	if pace == "" {
		pace = "normal"
	}
	rec := a.store.Recent(t.Name, now.Add(-time.Hour).Unix())
	down, probeErr := latestState(rec)
	return targetItem{
		ID: t.ID, UID: t.UID, Name: t.Name, Group: t.Group, Type: t.Type, Host: t.Host, Port: t.Port, Addr: targetAddr(t),
		IntervalSec: int(iv.Seconds()), IntervalSet: t.IntervalSec, Pace: pace, Options: maskedOptions(t), Origin: t.Origin, Down: down, ProbeError: probeErr,
		Last1h:  calcStats(rec),
		Last24h: calcStats(a.store.Recent(t.Name, now.Add(-24*time.Hour).Unix())),
	}
}

// latestState: down means the last measured round got no reply. A round that
// could not be measured says nothing about the target; it is reported as
// probe_error.
func latestState(rec []Round) (down bool, probeErr string) {
	for i := len(rec) - 1; i >= 0; i-- {
		if rec[i].S == 0 {
			if i == len(rec)-1 {
				probeErr = rec[i].E
			}
			continue
		}
		return rec[i].R == 0, probeErr
	}
	return false, probeErr
}

// write gates every target change. Always routed so a read-only instance
// answers with a reason instead of a bare 405; every write goes DB first, then
// Runner.Reload.
func (a *webApp) write(h func(w http.ResponseWriter, r *http.Request, id int64)) http.HandlerFunc {
	return a.guard(func(w http.ResponseWriter, r *http.Request) {
		if !a.canEdit() {
			msg := "read-only: configure a login account or restart with --localhost to make changes"
			if a.cfg.cluster().isFollower() {
				msg = "read-only: create an admin account on the leader (accounts sync to followers) or restart with --localhost to make changes"
			}
			jsonErr(w, http.StatusForbidden, msg)
			return
		}
		if !sameOrigin(r) {
			jsonErr(w, http.StatusForbidden, "cross-origin request refused")
			return
		}
		if !a.authRequired() && !a.hostOK(r.Host) {
			jsonErr(w, http.StatusForbidden, hostRefusal(r.Host))
			return
		}
		sess, ok := a.sessionOf(r)
		if !ok {
			jsonErr(w, http.StatusUnauthorized, "sign in first")
			return
		}
		if sess.role != roleAdmin {
			jsonErr(w, http.StatusForbidden, "admin account required")
			return
		}
		id, ok := pathID(w, r)
		if !ok {
			return
		}
		h(w, r, id)
	})
}

// pathID reads the optional {id} path value; 0 when the route has none.
func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	v := r.PathValue("id")
	if v == "" {
		return 0, true
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n <= 0 {
		jsonErr(w, http.StatusBadRequest, "bad id")
		return 0, false
	}
	return n, true
}

func decodeTarget(w http.ResponseWriter, r *http.Request) (TargetCfg, bool) {
	var t TargetCfg
	// JSON content type forces a CORS preflight on cross-site requests, which we
	// never answer — so a form on another site can't drive these endpoints.
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		jsonErr(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
		return t, false
	}
	// Unknown fields are refused: a typo such as "interval" for "interval_sec"
	// would otherwise create the target with a setting nobody asked for.
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&t); err != nil {
		badTargetJSON(w, err)
		return t, false
	}
	if err := normalizeTarget(&t); err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return t, false
	}
	return t, true
}

func badTargetJSON(w http.ResponseWriter, err error) {
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		jsonErr(w, http.StatusRequestEntityTooLarge, "request body is too large")
		return
	}
	msg := "bad JSON: " + err.Error()
	if f, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
		msg = "unknown field " + f + "; accepted fields: id, name, type, host, port, pace, interval_sec, options, group"
	}
	jsonErr(w, http.StatusBadRequest, msg)
}

func (a *webApp) done(w http.ResponseWriter, t TargetCfg, err error, verb string) {
	switch {
	case errors.Is(err, errNameTaken), errors.Is(err, errNameDeleted), errors.Is(err, errNameSynced),
		errors.Is(err, errSynced), errors.Is(err, errNotSynced), errors.Is(err, errNotStopped):
		jsonErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, errNotFound):
		jsonErr(w, http.StatusNotFound, err.Error())
	case err != nil:
		log.Printf("target %s: %v", verb, err)
		internalErr(w, err)
	default:
		if err := a.run.Reload(); err != nil {
			log.Printf("reload after %s: %v", verb, err)
		}
		log.Printf("web: target %s %q (%s)", verb, t.Name, targetAddr(t))
		t.Options = maskedOptions(t)
		writeJSON(w, t)
	}
}

func (a *webApp) registerTargets(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/targets", a.guard(a.handleTargets))
	mux.HandleFunc("POST /api/targets", a.write(a.createTarget))
	// Export and import of the target list as a "netping-targets" file (see
	// targetsio.go). Export is gated like GET /api/targets — the file says nothing
	// that list does not — so it works on a read-only instance too. Import changes
	// what this host probes, so it takes the same gate as every other write:
	// an admin session (or localhost with no login) and a same-origin request.
	mux.HandleFunc("GET /api/targets/export", a.guard(func(w http.ResponseWriter, r *http.Request) {
		serveTargetsExport(w, a.store, "fogping")
	}))
	mux.HandleFunc("POST /api/targets/import", a.write(func(w http.ResponseWriter, r *http.Request, _ int64) {
		serveTargetsImport(w, r, a.store, a.run)
	}))
	mux.HandleFunc("PUT /api/targets/{id}", a.write(a.updateTarget))
	mux.HandleFunc("DELETE /api/targets/{id}", a.write(a.deleteTarget))
	mux.HandleFunc("POST /api/targets/{id}/stop", a.write(a.stopTarget))
	mux.HandleFunc("POST /api/targets/{id}/resume", a.write(a.resumeTarget))
}

// registerCluster adds the cluster routes. They exist on every instance, so a
// client always gets a reason: on one that is not a leader the leader routes
// answer 404 saying so.
func (a *webApp) registerCluster(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/cluster", a.guard(a.handleCluster))
	mux.HandleFunc("POST /api/cluster/join", a.handleJoin)
	mux.HandleFunc("GET /api/cluster/config", a.handleConfig)
	mux.HandleFunc("POST /api/cluster/report", a.handleReport)
	mux.HandleFunc("POST /api/cluster/leader", a.write(a.becomeLeader))
	mux.HandleFunc("POST /api/cluster/follow", a.write(a.followLeader))
	mux.HandleFunc("POST /api/cluster/leave", a.write(a.leaveCluster))
	mux.HandleFunc("POST /api/cluster/join-codes", a.write(a.createJoinCode))
	mux.HandleFunc("DELETE /api/cluster/nodes/{id}", a.write(a.revokeClusterNode))
}

func (a *webApp) targetByID(id int64) TargetCfg {
	for _, x := range a.run.Targets() {
		if x.ID == id {
			return x
		}
	}
	return TargetCfg{ID: id}
}

func (a *webApp) stopTarget(w http.ResponseWriter, r *http.Request, id int64) {
	a.done(w, a.targetByID(id), a.store.StopTarget(id), "stopped")
}

func (a *webApp) resumeTarget(w http.ResponseWriter, r *http.Request, id int64) {
	err := a.store.ResumeTarget(id)
	if err == nil {
		a.cfg.cluster().requestSync()
	}
	var t TargetCfg
	a.store.db.QueryRow(`SELECT id, uid, name FROM targets WHERE id=?`, id).Scan(&t.ID, &t.UID, &t.Name)
	a.done(w, t, err, "resumed")
}

func (a *webApp) createTarget(w http.ResponseWriter, r *http.Request, _ int64) {
	if t, ok := decodeTarget(w, r); ok {
		restoreMaskedSecrets(&t, nil)
		t, err := a.store.CreateTarget(t)
		a.done(w, t, err, "created")
	}
}

func (a *webApp) updateTarget(w http.ResponseWriter, r *http.Request, id int64) {
	if t, ok := decodeTarget(w, r); ok {
		t.ID = id
		old := a.targetByID(id)
		restoreMaskedSecrets(&t, &old)
		if err := normalizeTarget(&t); err != nil {
			jsonErr(w, http.StatusBadRequest, err.Error())
			return
		}
		t, err := a.store.UpdateTarget(t)
		a.done(w, t, err, "updated")
	}
}

func (a *webApp) deleteTarget(w http.ResponseWriter, r *http.Request, id int64) {
	a.done(w, a.targetByID(id), a.store.DeactivateTarget(id), "deleted")
}

// handleSeries returns raw rounds. Supports either minutes=N (recent window)
// or from/to unix (arbitrary range). No thinning: every sample is returned as
// stored.
func (a *webApp) handleSeries(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	name := q.Get("target")
	from, to, ok := rangeParams(w, q)
	if !ok {
		return
	}
	if from == 0 || to == 0 {
		minutes, _ := strconv.Atoi(q.Get("minutes"))
		if minutes <= 0 || minutes > maxDays*1440 { // up to 93 days
			minutes = 360
		}
		to = time.Now().Unix()
		from = to - int64(minutes)*60
	}
	if nodeID, _ := strconv.ParseInt(q.Get("node"), 10, 64); nodeID > 0 {
		uid, ok := a.store.nodeTargetUID(nodeID, name)
		if !ok {
			writeJSON(w, Series{Tier: "raw", Rounds: []Round{}})
			return
		}
		writeJSON(w, a.store.ReadNodeRange(r.Context(), nodeID, uid, from, to))
		return
	}
	writeJSON(w, a.store.ReadRange(r.Context(), name, from, to))
}

// sameOrigin rejects browser requests whose Origin doesn't match the Host they were
// sent to. Non-browser clients (curl) send no Origin and are let through to auth.
func sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	u, err := url.Parse(o)
	if err != nil || u.Host != r.Host {
		return false
	}
	// A page served over TLS is not written to from a plain-http origin.
	return !viaTLS(r) || u.Scheme == "https"
}

// literalHost reports whether a Host header names this machine by an IP
// address or as localhost. Without a login, a write is the only thing that
// checks it: a page on a domain the attacker controls can rebind that domain
// to 127.0.0.1 (DNS rebinding), and its requests then carry an Origin equal to
// their Host, so sameOrigin alone lets them through to an editable instance
// that trusts everyone. The Host such a page sends is always its own domain
// name, never an IP literal or localhost, so refusing names closes that path
// while every way of opening the UI directly still works. An empty Host
// (HTTP/1.0 tools) is not a browser and passes.
func literalHost(hostport string) bool {
	if hostport == "" {
		return true
	}
	h := hostport
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		h = host
	}
	h = strings.TrimSuffix(strings.TrimPrefix(h, "["), "]")
	if strings.EqualFold(h, "localhost") {
		return true
	}
	_, err := netip.ParseAddr(h)
	return err == nil
}

// maxAllowHosts bounds --allow-host: a handful of names is the use, a long
// list is a mistake.
const maxAllowHosts = 32

// parseAllowHosts reads --allow-host: comma-separated host names, no ports, no
// wildcards. Each is stored lower-case without a trailing dot.
func parseAllowHosts(list string) ([]string, error) {
	var out []string
	for _, f := range strings.Split(list, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		h := normalHostName(f)
		if h == "" {
			return nil, fmt.Errorf("--allow-host: %q is not a host name (give names like fogping.example.com, without a port, scheme or wildcard)", f)
		}
		out = append(out, h)
	}
	if len(out) > maxAllowHosts {
		return nil, fmt.Errorf("--allow-host: %d names, at most %d", len(out), maxAllowHosts)
	}
	return out, nil
}

// normalHostName returns s lower-cased without a trailing dot when it is a
// plain DNS name (letters, digits, hyphens; labels of 1-63, 253 in all), else "".
func normalHostName(s string) string {
	s = strings.TrimSuffix(strings.ToLower(s), ".")
	if s == "" || len(s) > 253 {
		return ""
	}
	for _, l := range strings.Split(s, ".") {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return ""
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return ""
			}
		}
	}
	return s
}

// hostName is the name part of a Host header, normalised, or "" when it is
// not a plain name.
func hostName(hostport string) string {
	h := hostport
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		h = host
	}
	return normalHostName(h)
}

// hostOK is literalHost widened by --allow-host. A rebinding page sends its own
// domain, which is never one the operator named, so this stays closed to it.
func (a *webApp) hostOK(hostport string) bool {
	if literalHost(hostport) {
		return true
	}
	if h := hostName(hostport); h != "" {
		for _, ok := range a.cfg.AllowHosts {
			if h == ok {
				return true
			}
		}
	}
	return false
}

// hostRefusal says why a host name was refused and what one line fixes it.
func hostRefusal(hostport string) string {
	fix := "start fogping with --allow-host=NAME (the name in your browser's address bar) or set a login"
	if h := hostName(hostport); h != "" {
		fix = "if this is your own address, start fogping with --allow-host=" + h + " or set a login"
	}
	return "without a login, fogping answers only at localhost, an IP address or a name given with --allow-host (protection against DNS rebinding); " + fix
}

// viaTLS reports whether the browser reached us over HTTPS: directly, or
// through a proxy that says so. Only the cookie's Secure flag and the origin
// check read it, and both only get stricter, so a forged header gains nothing.
func viaTLS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// surelyTLS is viaTLS for what is not only stricter: the header counts only
// when a --trusted-proxy sent it. HSTS uses it, so a client cannot make a plain
// HTTP answer carry HSTS by forging X-Forwarded-Proto.
func surelyTLS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return isTrustedProxy(host) && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// rangeParams reads the optional from and to (unix seconds). One that is given
// but is not a number, or a range that ends before it starts, is a 400, not a
// silent fall back to the default window.
func rangeParams(w http.ResponseWriter, q url.Values) (from, to int64, ok bool) {
	for _, p := range []struct {
		key string
		dst *int64
	}{{"from", &from}, {"to", &to}} {
		v := q.Get(p.key)
		if v == "" {
			continue
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			jsonErr(w, http.StatusBadRequest, p.key+" must be unix seconds")
			return 0, 0, false
		}
		*p.dst = n
	}
	if from > 0 && to > 0 && from > to {
		jsonErr(w, http.StatusBadRequest, "from is after to")
		return 0, 0, false
	}
	return from, to, true
}

// loginBodyWait bounds how long a login body may take to arrive.
var loginBodyWait = 10 * time.Second
