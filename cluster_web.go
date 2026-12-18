package main

// Setting up a cluster from the web UI: a standalone host can become a leader,
// or join a leader with a join code, without a restart and without a command
// line. Both are console writes (--edit, a session, same origin) and are
// remembered, so the next start keeps the role.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// leaderMarkerName in the data directory makes this host a leader at every
// start, as --leader does. Written when the role is chosen in the web UI.
const leaderMarkerName = "cluster-leader"

func hasLeaderMarker(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, leaderMarkerName))
	return err == nil
}

func writeLeaderMarker(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, leaderMarkerName),
		[]byte("This host leads its fogping cluster (chosen in the web UI). Delete this file to stop leading.\n"), 0o600)
}

// cluster is the current role; the web UI can change it once, from standalone.
func (c *Config) cluster() *Cluster {
	if p := c.live.Load(); p != nil {
		return p
	}
	return c.Cluster
}

var errNotStandalone = errors.New("this fogping is already in a cluster")

// becomeLeader is POST /api/cluster/leader.
func (a *webApp) becomeLeader(w http.ResponseWriter, r *http.Request, _ int64) {
	a.cfg.roleMu.Lock()
	defer a.cfg.roleMu.Unlock()
	if a.cfg.cluster() != nil {
		jsonErr(w, http.StatusConflict, errNotStandalone.Error())
		return
	}
	if err := writeLeaderMarker(a.cfg.DataDir); err != nil {
		internalErr(w, fmt.Errorf("saving the leader role: %w", err))
		return
	}
	a.cfg.live.Store(newLeader())
	log.Printf("cluster: this host is now a leader (chosen in the web UI)")
	writeJSON(w, map[string]any{"role": roleLeader})
}

// followLeader is POST /api/cluster/follow: join a leader with a join code.
func (a *webApp) followLeader(w http.ResponseWriter, r *http.Request, _ int64) {
	var body struct {
		Leader   string `json:"leader"`
		Code     string `json:"code"`
		NodeName string `json:"node_name"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if strings.TrimSpace(body.Code) == "" {
		jsonErr(w, http.StatusBadRequest, "a join code is needed: make one on the leader")
		return
	}
	if strings.TrimSpace(body.NodeName) == "" {
		body.NodeName, _ = os.Hostname()
	}
	a.cfg.roleMu.Lock()
	defer a.cfg.roleMu.Unlock()
	if a.cfg.cluster() != nil {
		jsonErr(w, http.StatusConflict, errNotStandalone.Error())
		return
	}
	c := newFollower(clusterFile{})
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	f, err := joinCluster(ctx, a.cfg.DataDir, body.Leader, body.NodeName, body.Code, c.client)
	if err != nil {
		jsonErr(w, http.StatusBadRequest, strings.Replace(err.Error(), "--join needs", "the leader field needs", 1))
		return
	}
	c.file = f
	a.cfg.live.Store(c)
	go c.syncLoop(a.store, a.run, a.cfg.Stop)
	go c.reportLoop(a.store, a.cfg.Stop)
	log.Printf("cluster: joined %s as %q (from the web UI)", f.Leader, f.NodeName)
	writeJSON(w, map[string]any{"role": roleFollower, "leader": f.Leader, "node_name": f.NodeName})
}
