package main

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestBrowserServer serves the real router, login and CSP included, on a
// random loopback port for the browser tests in browser/. It is skipped
// unless they start it, and stops when they signal it (or after 5 minutes).
//
// BROWSER_TEST_SERVE=cluster serves a leader and a follower that joined it
// for real instead, both with --edit and no login: the follower has a synced
// target, a local one, one paused here and a name clash. The leader verifies
// registration keys with the test key pair (license_test.go).
func TestBrowserServer(t *testing.T) {
	switch os.Getenv("BROWSER_TEST_SERVE") {
	case "":
		t.Skip("started by the browser tests in browser/")
	case "cluster":
		leader, follower := browserCluster(t)
		fmt.Println("BROWSER_TEST_LEADER_URL=" + leader)
		fmt.Println("BROWSER_TEST_URL=" + follower)
	default:
		srv := httptest.NewServer(newMux(&Config{}, nil, nil, map[string]string{"admin": "browser-test-password"}))
		defer srv.Close()
		fmt.Println("BROWSER_TEST_URL=" + srv.URL)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	<-ctx.Done()
}

func browserCluster(t *testing.T) (leaderURL, followerURL string) {
	probe := ProbeCfg{IntervalSec: 3600, Packets: 1, TimeoutMs: 50}
	ls := newTestStore(t)
	lrun := NewRunner(probe, ls, NewDetector(ls))
	lc := newLeader()
	reg := loadRegistration(t.TempDir(), testLicenseKeys) // unregistered; the browser test installs the golden key
	lsrv := httptest.NewServer(newMux(&Config{Editable: true, Cluster: lc, Reg: reg}, ls, lrun, nil))
	t.Cleanup(lsrv.Close)
	for _, n := range []string{"edge-tokyo", "edge-paris", "shared-dns"} {
		if _, err := ls.CreateTarget(tcpTarget(n)); err != nil {
			t.Fatal(err)
		}
	}
	code, _ := lc.codes.issue(15*time.Minute, 1, time.Now())

	dir := filepath.Join(t.TempDir(), "follower")
	os.MkdirAll(dir, 0o755)
	c := newFollower(clusterFile{})
	f, err := joinCluster(context.Background(), dir, lsrv.URL, "sh-01", code, c.client)
	if err != nil {
		t.Fatal(err)
	}
	c.file = f
	fs, err := NewStore(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fs.Close() })
	fs.CreateTarget(tcpTarget("shared-dns")) // local, clashes with the leader's
	fs.CreateTarget(tcpTarget("office-gw"))  // local
	frun := NewRunner(probe, fs, NewDetector(fs))
	c.syncOnce(fs, frun)
	var paris int64
	fs.db.QueryRow(`SELECT id FROM targets WHERE name = 'edge-paris'`).Scan(&paris)
	if err := fs.StopTarget(paris); err != nil {
		t.Fatal(err)
	}
	frun.Reload()
	fsrv := httptest.NewServer(newMux(&Config{Editable: true, Cluster: c}, fs, frun, nil))
	t.Cleanup(fsrv.Close)
	return lsrv.URL, fsrv.URL
}
