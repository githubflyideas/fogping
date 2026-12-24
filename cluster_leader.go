package main

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// The leader side of a cluster (docs/CLUSTER.md).
//
// A leader hands its own targets to followers and keeps a list of them. It
// never reaches out to a follower: followers pull, so they work behind NAT and
// firewalls. Three secrets are involved and each does one thing:
//
//   - a join code, short-lived and kept in memory only, admits a new node once
//     (or N times);
//   - a node token, 256 random bits, lets that node pull its configuration and
//     nothing else; the leader stores only its SHA-256;
//   - the console login, unchanged, is what creates codes and revokes nodes.

const (
	clusterProtocol = 1
	// maxFreeNodes counts the leader too: a leader and two followers run
	// without registration. A fourth node is refused; nodes already in the
	// cluster are never stopped.
	maxFreeNodes = 3

	joinCodeTTLDefault = 15 * time.Minute
	joinCodeTTLMax     = 24 * time.Hour
	joinCodeUsesMax    = 100
)

var (
	errNodeLimit = errors.New("node limit reached")
	errNodeName  = errors.New("a node with this name is already in the cluster")
	errBadCode   = errors.New("join code is not valid: wrong, expired or used up")
)

// joinCodes lives in memory: a leader restart voids every code, which is right
// for a credential meant to be used within minutes.
type joinCodes struct {
	mu    sync.Mutex
	codes map[string]*joinCode // by SHA-256 of the code
	// spent remembers each node a code admitted, by code and name, until the
	// code expires: if the reply carrying the token was lost, the same code
	// and name retry and get a fresh token for the same node instead of a
	// ghost row eating quota. Only a node that never used its token and was
	// not revoked counts as such a retry (see reissue in handleJoin).
	spent map[string]spentJoin
}

type spentJoin struct {
	nodeID  int64
	expires time.Time
}

type joinCode struct {
	expires time.Time
	left    int
}

func newJoinCodes() *joinCodes {
	return &joinCodes{codes: map[string]*joinCode{}, spent: map[string]spentJoin{}}
}

// issue makes a code. It is returned once and never logged or stored.
func (j *joinCodes) issue(ttl time.Duration, uses int, now time.Time) (string, time.Time) {
	code := strings.ToLower(rand.Text()) // 26 base32 characters, 130 random bits
	exp := now.Add(ttl)
	j.mu.Lock()
	defer j.mu.Unlock()
	for k, c := range j.codes { // drop dead ones while here
		if c.left <= 0 || now.After(c.expires) {
			delete(j.codes, k)
		}
	}
	for k, sp := range j.spent {
		if !now.Before(sp.expires) {
			delete(j.spent, k)
		}
	}
	j.codes[sha256Hex(code)] = &joinCode{expires: exp, left: uses}
	return code, exp
}

// use spends one use of code if it is valid, but only when admit succeeds:
// a join refused for its name or for the node limit leaves the code intact.
// The lock covers admit, so a one-use code admits exactly one node.
// reissue reports whether the remembered node was still waiting for its first
// token; when it was not (in service, or revoked), this is no retry and the
// code is judged afresh.
func (j *joinCodes) use(code string, name string, now time.Time, admit func() (int64, error), reissue func(id int64) (bool, error)) (int64, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	h := sha256Hex(strings.ToLower(strings.TrimSpace(code)))
	key := h + "\x00" + name
	if sp, ok := j.spent[key]; ok && now.Before(sp.expires) {
		// Lost-reply retry: same code, same name, same node, fresh token.
		done, err := reissue(sp.nodeID)
		if err != nil {
			return 0, err
		}
		if done {
			return sp.nodeID, nil
		}
		delete(j.spent, key)
	}
	c, ok := j.codes[h]
	if !ok || c.left <= 0 || now.After(c.expires) {
		return 0, errBadCode
	}
	id, err := admit()
	if err != nil {
		return 0, err
	}
	c.left--
	j.spent[key] = spentJoin{nodeID: id, expires: c.expires}
	return id, nil
}

func sha256Hex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func newNodeToken() string {
	b := make([]byte, 32)
	rand.Read(b) // never fails since Go 1.24: it crashes the program instead
	return hex.EncodeToString(b)
}

// clusterNode is one follower as the leader sees it.
type clusterNode struct {
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	Created         int64  `json:"created"`
	LastSeen        int64  `json:"last_seen"` // unix seconds; 0 = never pulled
	AppliedRevision int64  `json:"applied_revision"`
	Version         string `json:"version"`
	Addr            string `json:"addr"`
	Revoked         bool   `json:"revoked"`
}

// normalizeNodeName applies the target-name rules; "self" is the leader's own.
func normalizeNodeName(n string) (string, error) {
	n = strings.TrimSpace(n)
	if n == "" || utf8.RuneCountInString(n) > 64 || strings.ContainsFunc(n, unicode.IsControl) {
		return "", errors.New("node name must be 1 to 64 printable characters")
	}
	if strings.EqualFold(n, "self") {
		return "", errors.New(`node name "self" is the leader's own`)
	}
	return n, nil
}

// addNode admits a follower: the node limit and the name are checked and the
// row written in one transaction.
func (s *Store) addNode(name, tokenHash string, now time.Time, limit int) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var live, same int
	if err := tx.QueryRow(`SELECT COUNT(*), COUNT(CASE WHEN name = ? THEN 1 END) FROM cluster_nodes WHERE revoked = 0`, name).Scan(&live, &same); err != nil {
		return 0, err
	}
	if same > 0 {
		return 0, errNodeName
	}
	if live+1 >= limit { // +1: the leader
		if limit == maxFreeNodes {
			return 0, fmt.Errorf("%w: this cluster already has %d nodes (the leader and %d followers), the most it runs without registration", errNodeLimit, limit, limit-1)
		}
		return 0, fmt.Errorf("%w: this cluster already has %d nodes, the most its registration key allows", errNodeLimit, limit)
	}
	res, err := tx.Exec(`INSERT INTO cluster_nodes(name, token_sha256, created) VALUES(?,?,?)`, name, tokenHash, now.Unix())
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	return id, tx.Commit()
}

// nodeByToken finds the live node holding token.
func (s *Store) nodeByToken(token string) (clusterNode, bool) {
	var n clusterNode
	err := s.db.QueryRow(`SELECT id, name FROM cluster_nodes WHERE token_sha256 = ? AND revoked = 0`, sha256Hex(token)).Scan(&n.ID, &n.Name)
	return n, err == nil
}

func (s *Store) touchNode(id, applied int64, version, addr string, now time.Time) {
	if _, err := s.db.Exec(`UPDATE cluster_nodes SET last_seen=?, applied_revision=?, version=?, addr=? WHERE id=?`,
		now.Unix(), applied, version, addr, id); err != nil {
		log.Printf("cluster: recording node %d: %v", id, err)
	}
}

func (s *Store) clusterNodes() ([]clusterNode, error) {
	rows, err := s.db.Query(`SELECT id, name, created, last_seen, applied_revision, version, addr, revoked
	                           FROM cluster_nodes ORDER BY revoked, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []clusterNode{}
	for rows.Next() {
		var n clusterNode
		if err := rows.Scan(&n.ID, &n.Name, &n.Created, &n.LastSeen, &n.AppliedRevision, &n.Version, &n.Addr, &n.Revoked); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// deleteRevokedNode removes the tombstone row of an already-revoked node.
// It deletes only revoked rows: a live node is untouched (revoke it first),
// so this can never cut off a node that is still in service. The node's
// rounds and targets already went at revoke time; only the record goes.
func (s *Store) deleteRevokedNode(id int64) error {
	res, err := s.db.Exec(`DELETE FROM cluster_nodes WHERE id = ? AND revoked = 1`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errNotFound
	}
	return nil
}

func (s *Store) revokeNode(id int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE cluster_nodes SET revoked = 1 WHERE id = ? AND revoked = 0`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errNotFound
	}
	for _, q := range []string{`DELETE FROM node_rounds WHERE node_id = ?`, `DELETE FROM node_rounds_hourly WHERE node_id = ?`, `DELETE FROM node_targets WHERE node_id = ?`} {
		if _, err := tx.Exec(q, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// wireTarget is one target in the configuration a leader hands out.
type wireTarget struct {
	UID         string         `json:"uid"`
	Name        string         `json:"name"`
	Type        string         `json:"type"`
	Host        string         `json:"host"`
	Port        int            `json:"port"`
	Pace        string         `json:"pace"`
	IntervalSec int            `json:"interval_sec"`
	Options     map[string]any `json:"options,omitempty"`
	Group       string         `json:"group,omitempty"`
}

type leaderConfig struct {
	Protocol int          `json:"protocol"`
	Revision int64        `json:"revision"`
	Targets  []wireTarget `json:"targets"`
	// Accounts is the leader's whole account table (users.json), replaced
	// whole on the follower. Absent only from a leader too old to send it;
	// a follower then leaves its accounts as they are.
	Accounts *accountsSnapshot `json:"accounts,omitempty"`
}

// leaderConfig is what every follower gets: the leader's own active targets
// and the revision they are at, read together.
func (s *Store) leaderConfig() (leaderConfig, error) {
	out := leaderConfig{Protocol: clusterProtocol, Targets: []wireTarget{}}
	tx, err := s.ro.Begin()
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	if err := tx.QueryRow(`SELECT v FROM cluster_meta WHERE k = 'revision'`).Scan(&out.Revision); err != nil {
		return out, err
	}
	rows, err := tx.Query(`SELECT uid, name, type, host, port, pace, interval_sec, options, grp
	                         FROM targets WHERE active = 1 AND origin = 'local' ORDER BY id`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var t wireTarget
		var opts string
		if err := rows.Scan(&t.UID, &t.Name, &t.Type, &t.Host, &t.Port, &t.Pace, &t.IntervalSec, &opts, &t.Group); err != nil {
			return out, err
		}
		t.Options = decodeOptions(opts)
		out.Targets = append(out.Targets, t)
	}
	return out, rows.Err()
}

func (s *Store) clusterRevision() int64 {
	var v int64
	s.db.QueryRow(`SELECT v FROM cluster_meta WHERE k = 'revision'`).Scan(&v)
	return v
}

// Headers a follower sends with every pull.
const (
	hdrAppliedRevision = "Fogping-Applied-Revision"
	hdrVersion         = "Fogping-Version"
)

// leaderOnly loads the role once and returns it: the web UI can change it at
// any moment, so a handler must keep using this pointer, never load it again.
func (a *webApp) leaderOnly(w http.ResponseWriter) (*Cluster, bool) {
	c := a.cfg.cluster()
	if c == nil || c.Role != roleLeader {
		jsonErr(w, http.StatusNotFound, "this fogping is not a cluster leader (start it with --leader)")
		return nil, false
	}
	return c, true
}

// handleJoin admits a node for a join code. It needs no login: the code is the
// credential, and wrong codes count against the address like wrong passwords.
func (a *webApp) handleJoin(w http.ResponseWriter, r *http.Request) {
	c, ok := a.leaderOnly(w)
	if !ok {
		return
	}
	var body struct {
		Code     string `json:"code"`
		NodeName string `json:"node_name"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	name, err := normalizeNodeName(body.NodeName)
	if err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	key := loginClientKey(r)
	if wait, ok := a.joinThrottle.begin(key); !ok {
		w.Header().Set("Retry-After", retryAfter(wait))
		jsonErr(w, http.StatusTooManyRequests, "too many failed attempts, try again later")
		return
	}
	settled := false
	defer func() { // whatever happens below, the address's attempt slot is given back
		if !settled {
			a.joinThrottle.release(key)
		}
	}()
	token := newNodeToken()
	var id int64
	now := time.Now()
	id, err = c.codes.use(body.Code, name, now, func() (int64, error) {
		return a.store.addNode(name, sha256Hex(token), now, a.cfg.Reg.nodeLimit(now))
	}, func(nodeID int64) (bool, error) {
		// Only a node that never pulled with its first token: one in service
		// keeps it (a replayed code must not take it over), and a revoked one
		// gets none.
		res, err := a.store.db.Exec(`UPDATE cluster_nodes SET token_sha256 = ? WHERE id = ? AND revoked = 0 AND last_seen = 0`, sha256Hex(token), nodeID)
		if err != nil {
			return false, err
		}
		n, err := res.RowsAffected()
		return n == 1, err
	})
	settled = true
	switch {
	case errors.Is(err, errBadCode):
		a.joinThrottle.fail(key)
		log.Printf("cluster: refused a join from %s: %v", r.RemoteAddr, err)
		jsonErr(w, http.StatusForbidden, err.Error())
	case errors.Is(err, errNodeName):
		a.joinThrottle.success(key)
		jsonErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, errNodeLimit):
		a.joinThrottle.success(key)
		log.Printf("cluster: refused node %q from %s: %v", name, r.RemoteAddr, err)
		jsonErr(w, http.StatusForbidden, err.Error())
	case err != nil:
		a.joinThrottle.success(key)
		log.Printf("cluster: join: %v", err)
		internalErr(w, err)
	default:
		a.joinThrottle.success(key)
		log.Printf("cluster: node %q joined from %s", name, r.RemoteAddr)
		writeJSON(w, map[string]any{"node_id": id, "node_name": name, "token": token})
	}
}

// handleConfig serves a follower its configuration, with an ETag so an
// unchanged one costs a 304.
func (a *webApp) handleConfig(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := a.leaderOnly(w); !ok {
		return
	}
	// Token first: a valid 256-bit node token is never locked out by bad
	// guesses from the same address (shared NAT, a revoked node retrying).
	// The address lock only counts bad tokens.
	tok, isBearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	var node clusterNode
	ok := false
	if isBearer && tok != "" {
		node, ok = a.store.nodeByToken(tok)
	}
	if !ok {
		key := loginClientKey(r)
		if wait, allowed := a.configThrottle.begin(key); !allowed {
			w.Header().Set("Retry-After", retryAfter(wait))
			jsonErr(w, http.StatusTooManyRequests, "too many failed attempts, try again later")
			return
		}
		if lock := a.configThrottle.fail(key); lock > 0 {
			log.Printf("cluster: bad node token from %s; address locked for %v", r.RemoteAddr, lock)
		}
		jsonErr(w, http.StatusUnauthorized, "node token is not valid (revoked, or never issued here)")
		return
	}
	applied, _ := strconv.ParseInt(r.Header.Get(hdrAppliedRevision), 10, 64)
	ver := r.Header.Get(hdrVersion)
	if len(ver) > 40 {
		ver = ver[:40]
	}
	a.store.touchNode(node.ID, applied, ver, clientHost(r), time.Now())
	cfg, err := a.store.leaderConfig()
	if err != nil {
		internalErr(w, err)
		return
	}
	snap := a.userStore.snapshot()
	cfg.Accounts = &snap
	// The ETag carries the accounts version too: an account change alone
	// must not be answered 304.
	etag := fmt.Sprintf(`"r%d-a%d"`, cfg.Revision, snap.Version)
	w.Header().Set("ETag", etag)
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("If-None-Match")), []byte(etag)) == 1 {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	writeJSON(w, cfg)
}

// createJoinCode is a console write: an admin session, same origin.
func (a *webApp) createJoinCode(w http.ResponseWriter, r *http.Request, _ int64) {
	c, ok := a.leaderOnly(w)
	if !ok {
		return
	}
	body := struct {
		TTLMinutes int `json:"ttl_minutes"`
		Uses       int `json:"uses"`
	}{}
	if !decodeOptionalJSON(w, r, &body) {
		return
	}
	ttl := joinCodeTTLDefault
	if body.TTLMinutes != 0 {
		ttl = time.Duration(body.TTLMinutes) * time.Minute
	}
	if ttl < time.Minute || ttl > joinCodeTTLMax {
		jsonErr(w, http.StatusBadRequest, "ttl_minutes must be 1 to 1440")
		return
	}
	uses := body.Uses
	if uses == 0 {
		uses = 1
	}
	if uses < 1 || uses > joinCodeUsesMax {
		jsonErr(w, http.StatusBadRequest, fmt.Sprintf("uses must be 1 to %d", joinCodeUsesMax))
		return
	}
	code, exp := c.codes.issue(ttl, uses, time.Now())
	log.Printf("cluster: join code created (%d use(s), expires %s)", uses, exp.Format(time.RFC3339))
	writeJSON(w, map[string]any{"code": code, "expires_at": exp.Unix(), "uses": uses})
}

// revokeClusterNode is DELETE /api/cluster/nodes/{id}: on a live node it
// revokes the token; on an already-revoked node it deletes the tombstone
// record, so revoked rows do not pile up in the list forever.
func (a *webApp) revokeClusterNode(w http.ResponseWriter, r *http.Request, id int64) {
	if _, ok := a.leaderOnly(w); !ok {
		return
	}
	switch err := a.store.revokeNode(id); {
	case errors.Is(err, errNotFound):
		switch err := a.store.deleteRevokedNode(id); {
		case errors.Is(err, errNotFound):
			jsonErr(w, http.StatusNotFound, "no such node")
		case err != nil:
			internalErr(w, err)
		default:
			log.Printf("cluster: revoked node %d record deleted", id)
			writeJSON(w, map[string]bool{"ok": true})
		}
	case err != nil:
		internalErr(w, err)
	default:
		log.Printf("cluster: node %d revoked", id)
		writeJSON(w, map[string]bool{"ok": true})
	}
}

// decodeJSON reads a small JSON body with the API's rules: JSON content type,
// a size cap, no unknown fields.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		jsonErr(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			jsonErr(w, http.StatusRequestEntityTooLarge, "request body is too large")
			return false
		}
		jsonErr(w, http.StatusBadRequest, "bad JSON: "+err.Error())
		return false
	}
	return true
}

// decodeOptionalJSON is decodeJSON for a body that may be left out: an empty
// body, whether sent with Content-Length: 0 or chunked, keeps the defaults.
func decodeOptionalJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	br := bufio.NewReader(r.Body)
	if _, err := br.Peek(1); err == io.EOF {
		return true
	}
	r.Body = struct {
		io.Reader
		io.Closer
	}{br, r.Body}
	return decodeJSON(w, r, v)
}
