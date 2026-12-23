package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Clusters, loosely coupled (docs/CLUSTER.md).
//
// One leader, any number of followers, no election. A follower pulls the
// leader's targets every minute and probes them, keeps its data locally and
// keeps probing its last configuration when the leader is away. On a follower
// a synced target can be stopped, and local targets can be added; a sync never
// touches either choice. Accounts are the opposite: the leader's users.json
// table is the only one written, and a follower's copy is a read-only
// replica replaced whole by the same pull, so the same people sign in
// everywhere and account changes are made in one place.

const (
	roleLeader   = "leader"
	roleFollower = "follower"

	originLocal  = "local"
	originSynced = "synced"

	clusterFileName = "cluster.json"
	syncEvery       = time.Minute
)

// Cluster is this process's place in a cluster; nil in Config means standalone.
type Cluster struct {
	Role string

	codes *joinCodes // leader

	file    clusterFile // follower
	users   *UserStore  // account table: authoritative on a leader, a replica on a follower
	client  *http.Client
	syncNow chan struct{}
	mu      sync.Mutex
	status  followerStatus
	etag    string

	// Leaving from the web UI: quit ends this follower's loops, and syncMu
	// keeps a pull from applying while the synced targets are being let go.
	quit     chan struct{}
	quitOnce sync.Once
	syncMu   sync.Mutex
	joined   bool // true only on the startup that actually joined the cluster
}

// until is stop, or this follower leaving, whichever comes first.
func (c *Cluster) until(stop <-chan struct{}) <-chan struct{} {
	out := make(chan struct{})
	go func() {
		defer close(out)
		select {
		case <-stop:
		case <-c.quit:
		}
	}()
	return out
}

// left reports whether this follower has left the cluster.
func (c *Cluster) left() bool {
	select {
	case <-c.quit:
		return true
	default:
		return false
	}
}

// clusterFile is what --join leaves in the data directory (mode 0600): the
// node's token is in it, so it is as private as the password.
type clusterFile struct {
	Leader   string `json:"leader"`
	NodeName string `json:"node_name"`
	NodeID   int64  `json:"node_id"`
	Token    string `json:"token"`
}

// followerStatus is what GET /api/cluster reports on a follower.
type followerStatus struct {
	AppliedRevision int64          `json:"applied_revision"`
	LastSync        int64          `json:"last_sync"`    // unix seconds of the last answer from the leader
	LastAttempt     int64          `json:"last_attempt"` // unix seconds
	LastError       string         `json:"last_error,omitempty"`
	Conflicts       []syncConflict `json:"conflicts"`
	Skipped         []syncSkip     `json:"skipped"`
}

type syncConflict struct {
	UID    string `json:"uid"`
	Name   string `json:"name"`
	Kind   string `json:"kind"` // local, synced, stopped or deleted (cluster_sync.go)
	Reason string `json:"reason"`
}

type syncSkip struct {
	UID    string `json:"uid"`
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

func newLeader() *Cluster { return &Cluster{Role: roleLeader, codes: newJoinCodes()} }

func newFollower(f clusterFile) *Cluster {
	return &Cluster{
		Role: roleFollower, file: f, syncNow: make(chan struct{}, 1), quit: make(chan struct{}),
		status: followerStatus{Conflicts: []syncConflict{}, Skipped: []syncSkip{}},
		client: &http.Client{
			Timeout:   15 * time.Second,
			Transport: clusterTransport(),
			// A token must only ever go to the leader it was issued by.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func readClusterFile(dir string) (clusterFile, bool, error) {
	var f clusterFile
	b, err := os.ReadFile(filepath.Join(dir, clusterFileName))
	if errors.Is(err, os.ErrNotExist) {
		return f, false, nil
	}
	if err != nil {
		return f, false, err
	}
	if err := json.Unmarshal(b, &f); err != nil || f.Leader == "" || f.Token == "" {
		return f, false, fmt.Errorf("%s is damaged; run fogping --leave=keep and join again", clusterFileName)
	}
	return f, true, nil
}

// writeClusterFile replaces the file in one step, owner-only.
func writeClusterFile(dir string, f clusterFile) error {
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, clusterFileName+".tmp*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, clusterFileName))
}

// leaderURL checks a --join address: http or https, a host, nothing else.
func leaderURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("--join needs the leader's address, such as https://leader.example.com:8518 (got %q)", raw)
	}
	return u.Scheme + "://" + u.Host, nil
}

// joinCluster makes this host a follower. With a cluster.json for the same
// leader already in place it does nothing, so the same command can sit in a
// unit file or a container and restart freely without spending the code.
func joinCluster(ctx context.Context, dir, rawLeader, nodeName, code string, client *http.Client) (clusterFile, error) {
	leader, err := leaderURL(rawLeader)
	if err != nil {
		return clusterFile{}, err
	}
	if f, ok, err := readClusterFile(dir); err != nil {
		return f, err
	} else if ok {
		if f.Leader != leader {
			return f, fmt.Errorf("this host already follows %s; run fogping --leave=keep (or --leave=stop) before joining %s", f.Leader, leader)
		}
		return f, nil
	}
	if strings.TrimSpace(code) == "" {
		return clusterFile{}, errors.New("--join needs a join code in FOGPING_JOIN_CODE (create one on the leader)")
	}
	name, err := normalizeNodeName(nodeName)
	if err != nil {
		return clusterFile{}, fmt.Errorf("--node-name: %v", err)
	}
	body, _ := json.Marshal(map[string]string{"code": code, "node_name": name})
	req, err := http.NewRequestWithContext(ctx, "POST", leader+"/api/cluster/join", bytes.NewReader(body))
	if err != nil {
		return clusterFile{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(hdrVersion, version)
	resp, err := client.Do(req)
	if err != nil {
		return clusterFile{}, fmt.Errorf("could not reach the leader: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		return clusterFile{}, fmt.Errorf("the leader refused to admit this node: %s", apiErrorText(resp.StatusCode, raw))
	}
	var got struct {
		NodeID   int64  `json:"node_id"`
		NodeName string `json:"node_name"`
		Token    string `json:"token"`
	}
	if err := json.Unmarshal(raw, &got); err != nil || got.Token == "" {
		return clusterFile{}, errors.New("the leader's answer to the join was not understood")
	}
	f := clusterFile{Leader: leader, NodeName: got.NodeName, NodeID: got.NodeID, Token: got.Token}
	if err := writeClusterFile(dir, f); err != nil {
		return f, fmt.Errorf("joined, but could not save %s: %v", clusterFileName, err)
	}
	return f, nil
}

func apiErrorText(status int, body []byte) string {
	var e struct{ Error string }
	if json.Unmarshal(body, &e) == nil && e.Error != "" {
		return e.Error
	}
	return http.StatusText(status)
}

// syncLoop pulls the configuration at start, every minute, and whenever a
// stopped target is resumed.
// loadAppliedRevision restores the last persisted applied revision on a
// follower startup so the first pull reports it instead of 0.
func (c *Cluster) loadAppliedRevision(store *Store) {
	if c == nil || c.Role != roleFollower || store == nil {
		return
	}
	rev := store.appliedRevision()
	c.mu.Lock()
	if c.status.AppliedRevision == 0 && rev > 0 {
		c.status.AppliedRevision = rev
	}
	c.mu.Unlock()
}

func (c *Cluster) syncLoop(store *Store, run *Runner, stop <-chan struct{}) {
	c.loadAppliedRevision(store)
	ctx := doneContext(stop)
	t := time.NewTicker(syncEvery)
	defer t.Stop()
	for {
		c.syncOnceContext(ctx, store, run)
		select {
		case <-stop:
			return
		case <-t.C:
		case <-c.syncNow:
		}
	}
}

// requestSync asks the loop for a pull now, without waiting for it.
func (c *Cluster) requestSync() {
	if c == nil || c.syncNow == nil {
		return
	}
	select {
	case c.syncNow <- struct{}{}:
	default:
	}
}

func (c *Cluster) syncOnce(store *Store, run *Runner) {
	c.syncOnceContext(context.Background(), store, run)
}

// syncOnceContext pulls without holding syncMu (leaving must not wait on the
// network), then applies under it, and only if the node has not left since.
func (c *Cluster) syncOnceContext(ctx context.Context, store *Store, run *Runner) {
	if c.left() || ctx.Err() != nil {
		return
	}
	if store.reconcile.Swap(false) {
		c.mu.Lock()
		c.etag = ""
		c.mu.Unlock()
	}
	cfg, changed, err := c.pull(ctx)
	c.syncMu.Lock()
	defer c.syncMu.Unlock()
	if c.left() || ctx.Err() != nil {
		return
	}
	now := time.Now().Unix()
	c.mu.Lock()
	c.status.LastAttempt = now
	if err != nil {
		if c.status.LastError != err.Error() {
			log.Printf("cluster: %v (probing goes on with the last configuration)", err)
		}
		c.status.LastError = err.Error()
		c.mu.Unlock()
		return
	}
	c.status.LastSync, c.status.LastError = now, ""
	c.mu.Unlock()
	if !changed {
		return
	}
	if cfg.Accounts != nil && c.users != nil {
		// The leader's account table replaces this host's whole, in the
		// same pull as the targets: one channel, one authority.
		applied, err := c.users.applySynced(*cfg.Accounts)
		if err != nil {
			c.mu.Lock()
			c.etag = ""
			c.status.LastError = "applying the leader's accounts: " + err.Error()
			c.mu.Unlock()
			log.Printf("cluster: applying the leader's accounts (version %d): %v", cfg.Accounts.Version, err)
			return
		}
		if applied {
			log.Printf("cluster: accounts synced from the leader (version %d, %d account(s))",
				cfg.Accounts.Version, len(cfg.Accounts.Users))
		}
	}
	res, err := store.applyLeaderConfig(cfg)
	if err != nil {
		c.mu.Lock()
		c.etag = ""
		c.status.LastError = "applying the configuration: " + err.Error()
		c.mu.Unlock()
		log.Printf("cluster: applying revision %d: %v", cfg.Revision, err)
		return
	}
	if err := run.Reload(); err != nil {
		log.Printf("cluster: reload: %v", err)
		c.mu.Lock()
		c.etag = ""
		c.status.LastError = "reloading targets: " + err.Error()
		c.mu.Unlock()
		return
	}
	c.mu.Lock()
	c.status.AppliedRevision = cfg.Revision
	c.status.Conflicts, c.status.Skipped = res.Conflicts, res.Skipped
	c.mu.Unlock()
	log.Printf("cluster: applied revision %d (%d added, %d updated, %d removed, %d conflicts, %d skipped)",
		cfg.Revision, res.Added, res.Updated, res.Removed, len(res.Conflicts), len(res.Skipped))
}

// pull fetches the configuration. changed is false for a 304.
func (c *Cluster) pull(ctx context.Context) (leaderConfig, bool, error) {
	var cfg leaderConfig
	req, err := http.NewRequestWithContext(ctx, "GET", c.file.Leader+"/api/cluster/config", nil)
	if err != nil {
		return cfg, false, err
	}
	req.Header.Set("Authorization", "Bearer "+c.file.Token)
	req.Header.Set(hdrVersion, version)
	c.mu.Lock()
	req.Header.Set(hdrAppliedRevision, fmt.Sprint(c.status.AppliedRevision))
	if c.etag != "" {
		req.Header.Set("If-None-Match", c.etag)
	}
	c.mu.Unlock()
	resp, err := c.client.Do(req)
	if err != nil {
		return cfg, false, fmt.Errorf("leader %s unreachable: %v", c.file.Leader, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	switch {
	case resp.StatusCode == http.StatusNotModified:
		return cfg, false, nil
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return cfg, false, fmt.Errorf("leader answered with a redirect (%d); a node token is never sent on", resp.StatusCode)
	case resp.StatusCode == http.StatusUnauthorized:
		return cfg, false, errors.New("the leader no longer accepts this node (revoked?)")
	case resp.StatusCode != http.StatusOK:
		return cfg, false, fmt.Errorf("leader: %s", apiErrorText(resp.StatusCode, raw))
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return cfg, false, fmt.Errorf("leader sent a configuration that is not valid JSON: %v", err)
	}
	if cfg.Protocol != clusterProtocol {
		return cfg, false, fmt.Errorf("leader speaks cluster protocol %d, this fogping %d: upgrade the older one", cfg.Protocol, clusterProtocol)
	}
	c.mu.Lock()
	c.etag = resp.Header.Get("ETag")
	c.mu.Unlock()
	return cfg, true, nil
}

func (c *Cluster) snapshot() followerStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.status
	s.Conflicts = append([]syncConflict{}, s.Conflicts...)
	s.Skipped = append([]syncSkip{}, s.Skipped...)
	return s
}

// handleCluster is GET /api/cluster: this node's role and, per role, what
// there is to see.
func (a *webApp) handleCluster(w http.ResponseWriter, r *http.Request) {
	c := a.cfg.cluster()
	if c == nil {
		writeJSON(w, map[string]any{"role": "standalone"})
		return
	}
	switch c.Role {
	case roleLeader:
		nodes, err := a.store.clusterNodes()
		if err != nil {
			internalErr(w, err)
			return
		}
		writeJSON(w, map[string]any{"role": roleLeader, "leader_flag": a.cfg.LeaderFlag, "revision": a.store.clusterRevision(),
			"node_limit": a.cfg.Reg.nodeLimit(time.Now()), "nodes": nodes})
	default:
		stopped, err := a.store.stoppedTargets()
		if err != nil {
			internalErr(w, err)
			return
		}
		writeJSON(w, map[string]any{"role": roleFollower, "leader": c.file.Leader, "node_name": c.file.NodeName,
			"node_id": c.file.NodeID, "status": c.snapshot(), "stopped": stopped})
	}
}

func (c *Cluster) isFollower() bool { return c != nil && c.Role == roleFollower }

// describe is the start-up line about the cluster; empty when standalone.
func (c *Cluster) describe() string {
	switch {
	case c == nil:
		return ""
	case c.Role == roleLeader:
		return fmt.Sprintf("cluster: leader · followers join with a code made in the web UI · accounts managed here sync to followers · up to %d nodes without registration", maxFreeNodes)
	default:
		return fmt.Sprintf("cluster: follower %q of %s · synced targets and accounts come from the leader; local targets can be added here", c.file.NodeName, c.file.Leader)
	}
}

// setupCluster decides this process's role from the flags and the data
// directory, joining first when --join asks for it.
func setupCluster(dir string, leader bool, join, nodeName, code string) (*Cluster, error) {
	f, member, err := readClusterFile(dir)
	if err != nil {
		return nil, err
	}
	switch {
	case leader && (join != "" || member):
		return nil, errors.New("--leader on a host that follows a leader: a node is one or the other (fogping --leave=keep first)")
	case leader || (hasLeaderMarker(dir) && join == "" && !member):
		return newLeader(), nil
	case join != "":
		if nodeName == "" {
			nodeName, _ = os.Hostname()
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		c := newFollower(clusterFile{})
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		f, err := joinCluster(ctx, dir, join, nodeName, code, c.client)
		if err != nil {
			return nil, err
		}
		if !member {
			log.Printf("cluster: joined %s as %q", f.Leader, f.NodeName)
		}
		c.file = f
		c.joined = !member
		return c, nil
	case member:
		return newFollower(f), nil
	}
	return nil, nil
}

// leaveCmd is fogping --leave=keep|stop.
func leaveCmd(dir, how string) error {
	if how != "keep" && how != "stop" {
		return fmt.Errorf("--leave takes keep (synced targets become local) or stop (they stop being probed), not %q", how)
	}
	path := filepath.Join(dir, clusterFileName)
	f, member, err := readClusterFile(dir)
	damaged := false
	if err != nil {
		// Allow --leave to recover a damaged cluster.json, as the error message instructs.
		if _, serr := os.Stat(path); serr != nil {
			return err
		}
		damaged = true
	} else if !member {
		return errors.New("this host is not in a cluster (no " + clusterFileName + " in " + dir + ")")
	}
	store, err := NewStore(dir, nil)
	if err != nil {
		return err
	}
	n, err := store.leaveCluster(how == "keep")
	store.Close()
	if err != nil {
		return err
	}
	// The synced accounts stay, as this host's own table now: they keep
	// signing in, and can be managed here again.
	if us, err := openUserStore(filepath.Join(dir, "users.json")); err == nil {
		if err := us.makeAuthoritative(); err != nil {
			return fmt.Errorf("left, but the accounts could not be made local: %w", err)
		}
	} else {
		return err
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	verb := "kept as local targets"
	if how == "stop" {
		verb = "stopped (history kept)"
	}
	if damaged {
		fmt.Printf("removed damaged %s; %d synced target(s) %s. Ask the leader's admin to revoke this node if it is still listed.\n", clusterFileName, n, verb)
		return nil
	}
	fmt.Printf("left the cluster of %s; %d synced target(s) %s. Ask the leader's admin to revoke node %q.\n", f.Leader, n, verb, f.NodeName)
	return nil
}

// clusterTransport dials the leader through guardConnect, so public-only mode
// also covers joining, syncing and reporting (the check runs on the address
// actually connected to), and ignores proxy variables, which would carry the
// node token to a host other than the leader.
func clusterTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	t.DialContext = (&net.Dialer{Timeout: 10 * time.Second, Control: guardConnect}).DialContext
	t.MaxResponseHeaderBytes = 64 << 10
	return t
}

// doneContext is a context cancelled when stop closes, so a request in flight
// ends with the loop instead of running out its timeout.
func doneContext(stop <-chan struct{}) context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-stop
		cancel()
	}()
	return ctx
}
