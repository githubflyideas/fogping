package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

var version = "dev"

// demoTarget is seeded into a brand-new database so the very first launch shows smoke.
var demoTarget = TargetCfg{Name: "Demo", Type: typeICMP, Host: "www.google.com", Pace: "fast"}

func main() {
	// Before anything else: fogping started as the launcher for one prober run
	// (external.go). Nothing of the normal start-up may run in that process.
	if len(os.Args) > 1 && os.Args[1] == probeExecArg {
		probeExec(os.Args[2:])
		return
	}
	localOnly := flag.Bool("localhost", false, "bind 127.0.0.1 only; put Caddy/Nginx in front for auth/TLS")
	days := flag.Int("days", defaultDays, fmt.Sprintf("days of history to keep (max %d); UI hides windows beyond this", maxDays))
	showVer := flag.Bool("version", false, "print version")
	zabbix := flag.Bool("zabbix", false, "serve a read-only GET /api/stats for the Zabbix template (needs FOGPING_ZABBIX_TOKEN)")
	probes := flag.Bool("probes", true, "load external probers from the probes/ directory next to the fogping binary, else ./probes (the release package ships the five official ones next to the binary; see docs/PROBE-PROTOCOL.md)")
	noProbes := flag.Bool("no-probes", false, "do not load external probers from probes/")
	trusted := flag.String("trusted-proxy", "", "reverse proxies (addresses or CIDR ranges, comma-separated) whose X-Forwarded-For is believed for login limits (also FOGPING_TRUSTED_PROXY)")
	allowHost := flag.String("allow-host", "", "host names (comma-separated) answered without a login, e.g. the name a reverse proxy serves (also FOGPING_ALLOW_HOST)")
	public := flag.Bool("public-only", false, "probe public addresses only; refuse private, loopback, link-local (also FOGPING_PUBLIC_ONLY=1)")
	check := flag.Bool("check", false, "check the configuration and this machine, report, and exit without starting")
	genTokenPath := flag.String("gen-token", "", "write a new random Zabbix token to this file (owner-only) and exit")
	leader := flag.Bool("leader", false, "be a cluster leader: followers pull this host's targets")
	join := flag.String("join", "", "follow the cluster leader at this address (join code in FOGPING_JOIN_CODE)")
	nodeName := flag.String("node-name", "", "this follower's name in the cluster (default: the host name)")
	leave := flag.String("leave", "", "leave the cluster and exit: keep (synced targets become local) or stop")
	if code, handled := resetPasswordMain(os.Args); handled {
		os.Exit(code)
	}
	args := aliasArgs(os.Args[1:])
	for _, a := range args {
		if a == "help" { // `fogping help` would otherwise be rejected as a bad auth arg
			printHelp(os.Stdout)
			return
		}
	}
	// Our own help (stdout, examples first) instead of the flag package's dump on
	// stderr; on a bad flag, one line and a pointer — not the whole help.
	flag.CommandLine.Init("fogping", flag.ContinueOnError)
	flag.CommandLine.SetOutput(io.Discard)
	flagArgs, authArgs := splitArgs(args)
	if err := flag.CommandLine.Parse(flagArgs); err != nil {
		if err == flag.ErrHelp {
			printHelp(os.Stdout)
			return
		}
		fmt.Fprintf(os.Stderr, "fogping: %v\nRun './fogping --help' for examples.\n", err)
		os.Exit(2)
	}
	var err error
	if *showVer {
		fmt.Println("fogping", version)
		return
	}

	if *genTokenPath != "" {
		if err := genToken(os.Stdout, *genTokenPath); err != nil {
			fmt.Fprintf(os.Stderr, "fogping: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if *leave != "" {
		if err := leaveCmd(defaultConfig().DataDir, *leave); err != nil {
			fmt.Fprintf(os.Stderr, "fogping: %v\n", err)
			os.Exit(1)
		}
		return
	}

	// Probers are on by default; --no-probes (or --probes=false) turns them
	// off. Whether the user said so matters for --public-only: an explicit
	// --probes with it is refused, the default simply gives way (prepare).
	probesSaid := flagSaid("probes", "no-probes")
	st, problems := prepare(startFlags{days: *days, localOnly: *localOnly, zabbix: *zabbix,
		probe: *probes && !*noProbes, probeDefaulted: !probesSaid, publicOnly: *public},
		append(authArgs, flag.Args()...), os.Getenv)
	publicOnly.Store(st.publicOnly)
	tp := *trusted
	if tp == "" {
		tp = os.Getenv("FOGPING_TRUSTED_PROXY")
	}
	if ps, err := parseTrustedProxies(tp); err != nil {
		fmt.Fprintln(os.Stderr, "fogping:", err)
		os.Exit(1)
	} else if len(ps) > 0 {
		trustedProxies.Store(&ps)
	}
	ah := *allowHost
	if ah == "" {
		ah = os.Getenv("FOGPING_ALLOW_HOST")
	}
	allowHosts, err := parseAllowHosts(ah)
	if err != nil {
		problems = append(problems, err)
	}
	if *check {
		os.Exit(runCheck(os.Stdout, st, problems))
	}
	if len(problems) > 0 {
		// Every refusal stands. They are only listed together, so one restart fixes all.
		for _, p := range problems {
			log.Printf("ERROR: %v", p)
		}
		log.Fatalf("fogping did not start: %d problem(s) above. './fogping --check' reports on the whole setup without starting.", len(problems))
	}
	cfg, users := st.cfg, st.users
	cfg.AllowHosts = allowHosts
	if len(allowHosts) > 0 && len(users) == 0 {
		log.Printf("no login: answering at %s besides localhost and IP addresses (--allow-host)", strings.Join(allowHosts, ", "))
	}
	// The variables have done their job; do not hand them to anything this
	// process might start.
	os.Unsetenv("FOGPING_PASSWD")
	os.Unsetenv("FOGPING_ZABBIX_TOKEN")
	if st.tokenIgnored {
		log.Printf("note: a Zabbix token is set but --zabbix was not given; the Zabbix stats API stays off")
	}
	if st.cliPasswd {
		log.Printf("WARNING: passwd= on the command line is visible to every account on this machine (ps, /proc) " +
			"and lands in shell history. Prefer FOGPING_PASSWD=... in the environment or passwd-file=PATH.")
	}

	cluster, err := setupCluster(cfg.DataDir, *leader, *join, *nodeName, os.Getenv("FOGPING_JOIN_CODE"))
	os.Unsetenv("FOGPING_JOIN_CODE")
	if err != nil {
		log.Fatalf("fogping did not start: %v", err)
	}
	if err := wireClusterAccounts(cfg, cluster, *join); err != nil {
		log.Fatalf("fogping did not start: accounts: %v", err)
	}
	cfg.Cluster = cluster
	cfg.LeaderFlag = *leader
	cfg.Reg = loadRegistration(cfg.DataDir, licenseKeys)
	if l := cfg.Reg.describe(time.Now()); l != "" {
		log.Print(l)
	}

	var probesLoaded []string
	if st.probes {
		probesLoaded = loadProbes(resolveProbesDir())
	} else {
		noteProbesDisabled(resolveProbesDir()) // the UI can still list what is installed
	}
	store, err := NewStore(cfg.DataDir, nil)
	if err != nil {
		log.Fatalf("store init failed: %v", err)
	}
	if n, err := store.TargetRows(); err == nil && n == 0 && !cluster.isFollower() {
		if _, err := store.CreateTarget(demoTarget); err != nil {
			// Not fatal (the user can add targets themselves) but never silent: an
			// empty first screen with no explanation looks like a broken install.
			log.Printf("WARNING: could not seed the demo target: %v", err)
		} else {
			log.Printf("new database — seeded a demo target (www.google.com)")
		}
	}

	detector := NewDetector(store)
	run := NewRunner(cfg.Probe, store, detector)
	if err := run.Reload(); err != nil {
		log.Fatalf("load targets: %v", err)
	}
	stop := make(chan struct{})
	cfg.Stop = stop
	goBackground(func() { store.flushLoop(stop) })
	goBackground(func() { housekeeping(cfg, store, stop) })
	if cluster.isFollower() {
		cluster.loadAppliedRevision(store)
		goBackground(func() { cluster.syncLoop(store, run, cluster.until(stop)) })
		goBackground(func() { cluster.reportLoop(store, cluster.until(stop)) })
	}

	logStartup(cfg, st, run, users, cluster, probesLoaded)

	srv := newWebServer(cfg, store, run, users)
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("web server: %v", err)
		}
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig
	// In order: stop taking requests and let those in flight finish, stop the
	// probes, then flush and close the database, so nothing writes to it after.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err := srv.Shutdown(ctx); err != nil {
		log.Printf("web server shutdown: %v", err)
	}
	cancel()
	close(stop)
	run.Stop()
	// Let the loops finish their current round, request or write. Each is
	// bounded by its own timeout; past this the store closes regardless.
	bgDone := waitGroup(&background, 20*time.Second)
	runDone := run.Wait(20 * time.Second)
	if !bgDone || !runDone {
		log.Printf("shutdown: some loops did not finish in time")
	}
	cleanupProbes()
	if err := store.Close(); err != nil { // final flush; waits for in-flight queries
		log.Printf("close: %v", err)
	}
	log.Printf("fogping shut down")
}

// flagSaid reports whether any of the named flags was given on the
// command line, as opposed to left at its default.
func flagSaid(names ...string) bool {
	said := false
	flag.Visit(func(f *flag.Flag) {
		for _, n := range names {
			if f.Name == n {
				said = true
			}
		}
	})
	return said
}

// wireClusterAccounts connects the account table to the cluster role:
// a follower's replica is replaced by the leader's at the first sync;
// standalone or leader, this host's table is the authoritative one (a
// replica left over from following a leader becomes this host's own,
// accounts and version kept).
func wireClusterAccounts(cfg *Config, cluster *Cluster, join string) error {
	if cluster != nil {
		cluster.users = cfg.Users
	}
	if cfg.Users != nil && (cluster == nil || cluster.Role == roleLeader) {
		if err := cfg.Users.makeAuthoritative(); err != nil {
			return err
		}
	}
	if cluster != nil && cluster.Role == roleFollower && cluster.joined {
		log.Printf("cluster: the leader's accounts replace this host's account table at the first sync; manage accounts on the leader")
	}
	return nil
}

// logStartup prints the up line, the cluster line, the security summary
// and the next steps.
func logStartup(cfg *Config, st setup, run *Runner, users map[string]string, cluster *Cluster, probesLoaded []string) {
	hasLogin := len(users) > 0 || (cfg.Users != nil && cfg.Users.HasUsers())
	mode := "read-only targets (configure a login or restart with --localhost to change them in the web UI)"
	if hasLogin || st.localOnly {
		mode = "targets editable in the web UI"
	}
	log.Printf("fogping %s up · %d targets · %s · listening on %s · data in %s · %d-day retention",
		version, len(run.Targets()), mode, cfg.Listen, cfg.DataDir, cfg.RetentionDays)
	if len(run.Targets()) == 0 {
		log.Printf("no active targets — add them in the web UI")
	}
	if l := cluster.describe(); l != "" {
		log.Printf("%s", l)
	}
	log.Printf("security summary (lines marked ! deserve a look):")
	for _, l := range securitySummary(st, probesLoaded) {
		log.Printf("  %s", l)
	}
	log.Printf("➜  open http://localhost%s for the smoke graph", portOf(cfg.Listen))
	printNextSteps(cfg, users, st.localOnly)
}

// splitArgs lets user=/passwd= and --flags come in any order. Go's flag package
// stops at the first non-flag argument, so `fogping user=a passwd=b --localhost`
// would otherwise treat --localhost as a stray positional. key=value words go to auth; flags
// and bare values (`--days 300`) stay with the flags.
// aliasArgs accepts the subcommand spellings pingping uses for the same two
// operations — `check` and `gen-token FILE` — so the family's commands read
// the same whichever binary is in front of you. Only the first argument is
// translated; everything after it is untouched.
func aliasArgs(args []string) []string {
	if len(args) == 0 {
		return args
	}
	switch args[0] {
	case "check":
		return append([]string{"--check"}, args[1:]...)
	case "gen-token":
		if len(args) < 2 {
			return []string{"--gen-token"} // flag parsing reports the missing value
		}
		return append([]string{"--gen-token=" + args[1]}, args[2:]...)
	}
	return args
}

func splitArgs(args []string) (flags, auth []string) {
	for _, a := range args {
		if !strings.HasPrefix(a, "-") && strings.Contains(a, "=") {
			auth = append(auth, a)
		} else {
			flags = append(flags, a)
		}
	}
	return flags, auth
}

// resolveAuth finds the login from, in order: user=/passwd=/passwd-file= on the
// command line, then FOGPING_USER with FOGPING_PASSWD or FOGPING_PASSWD_FILE in
// the environment. cliPasswd reports a password given as passwd= on the command
// line — which works, but every local account can read a process's arguments,
// while its environment (/proc/<pid>/environ) and a 0600 file are private to
// its owner.
func resolveAuth(args []string, getenv func(string) string) (users map[string]string, cliPasswd bool, err error) {
	hasUser, hasPw := false, false
	for _, a := range args {
		switch k, _, _ := strings.Cut(a, "="); k {
		case "user", "users":
			hasUser = true
		case "passwd", "password", "passwords":
			cliPasswd, hasPw = true, true
		case "passwd-file":
			hasPw = true
		}
	}
	all := append([]string(nil), args...)
	if u := getenv("FOGPING_USER"); u != "" && !hasUser {
		all = append(all, "user="+u)
	}
	pw, pwFile := getenv("FOGPING_PASSWD"), getenv("FOGPING_PASSWD_FILE")
	if !hasPw {
		switch {
		case pw != "" && pwFile != "":
			return nil, false, fmt.Errorf("set FOGPING_PASSWD or FOGPING_PASSWD_FILE, not both")
		case pwFile != "":
			all = append(all, "passwd-file="+pwFile)
		case pw != "":
			all = append(all, "passwd="+pw)
		}
	}
	users, err = parseAuthArgs(all)
	return users, cliPasswd, err
}

// parseAuthArgs parses trailing "user=a,b passwd=x,y" arguments into a cred map.
// passwd-file=PATH reads the passwords from a file instead, one per line, in the
// order of user=.
func parseAuthArgs(args []string) (map[string]string, error) {
	var users, pws []string
	fromFile := false
	for _, a := range args {
		k, v, ok := strings.Cut(a, "=")
		if !ok {
			return nil, fmt.Errorf("unrecognized argument %q (expected user=... passwd=...)", a)
		}
		switch k {
		case "user", "users":
			users = strings.Split(v, ",")
		case "passwd", "password", "passwords":
			if fromFile {
				return nil, fmt.Errorf("give passwd= or passwd-file=, not both")
			}
			pws = strings.Split(v, ",")
		case "passwd-file":
			if pws != nil {
				return nil, fmt.Errorf("give passwd= or passwd-file=, not both")
			}
			b, err := os.ReadFile(v)
			if err != nil {
				return nil, fmt.Errorf("passwd-file: %v", err)
			}
			fromFile = true
			pws = []string{}
			for _, line := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
				if line != "" {
					pws = append(pws, line)
				}
			}
		default:
			return nil, fmt.Errorf("unknown key %q (expected user=, passwd=, passwd-file=)", k)
		}
	}
	if len(users) == 0 && len(pws) == 0 {
		return nil, nil
	}
	if len(users) != len(pws) {
		return nil, fmt.Errorf("user count (%d) != passwd count (%d)", len(users), len(pws))
	}
	m := map[string]string{}
	for i := range users {
		if users[i] == "" || pws[i] == "" {
			return nil, fmt.Errorf("empty user or passwd at position %d", i+1)
		}
		m[users[i]] = pws[i]
	}
	return m, nil
}

// housekeeping: rollup on start and every 5 minutes; retention once a day.
func housekeeping(cfg *Config, store *Store, stop chan struct{}) {
	sched := &rollupSched{hot: time.Duration(cfg.HotDays) * 24 * time.Hour}
	sched.tick(store, time.Now())
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	last := ""
	for {
		select {
		case <-stop:
			return
		case <-tick.C:
		}
		now := time.Now()
		sched.tick(store, now)
		if day, due := retentionDue(last, now); due {
			last = day
			store.Retention(now, cfg.HotDays, cfg.RetentionDays)
		}
	}
}

func portOf(listen string) string {
	for i := len(listen) - 1; i >= 0; i-- {
		if listen[i] == ':' {
			return listen[i:]
		}
	}
	return ":8518"
}

// printNextSteps spoon-feeds the exact command line for whatever this start
// cannot do yet, so a first-time user never has to guess a flag from the
// chart page: no login yet → the login line. Every line can be copied as
// printed.
func printNextSteps(cfg *Config, users map[string]string, localOnly bool) {
	var lines []string
	hasLogin := len(users) > 0 || (cfg.Users != nil && cfg.Users.HasUsers())
	if !hasLogin && !localOnly {
		lines = append(lines,
			"  set a login:     ./fogping user=admin passwd=change-me",
			"  keep it private: FOGPING_PASSWD=change-me ./fogping user=admin   (the password stays off the command line)",
			"  or localhost:    ./fogping --localhost   (this machine only, editable without a login)")
	}
	lines = append(lines, "  every command:   ./fogping help")
	log.Printf("next steps — copy a line, restart, done:")
	for _, l := range lines {
		log.Printf("%s", l)
	}
}

// canEdit reports whether configuration writes are permitted: either login is
// configured (CLI or users.json) or the server is bound to localhost only.
func canEdit(hasLogin, localOnly bool) bool {
	return hasLogin || localOnly
}

// retentionDue says whether the daily retention should run now: once a day,
// at the first check from 00:05 on. A check that misses 00:05 (a long roll-up,
// a restart) runs it late rather than skipping the day.
func retentionDue(last string, now time.Time) (string, bool) {
	day := now.Format("2006-01-02")
	return day, day != last && (now.Hour() > 0 || now.Minute() >= 5)
}
