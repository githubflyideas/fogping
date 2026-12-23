package main

// External probers: a program in any language that speaks fogping-probe/1
// (docs/PROBE-PROTOCOL.md). On by default: the release package ships the five
// official probers in ./probes, and --no-probes turns loading off. Each
// directory under ./probes that holds a manifest.json and an executable file named
// `probe` registers one more probe type, through the same registry the built-in
// ones use — the official five and third-party probers follow exactly the same
// rules. A broken plugin is skipped with a log line; it never stops fogping.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	probesDirName   = "probes"
	manifestFile    = "manifest.json"
	probeExecutable = "probe"

	maxStderrLog  = 2048
	maxConcurrent = 8 // external processes running at once, across all targets
)

// runMargin is allowed on top of packets*(gap+timeout) before a prober is stopped.
var runMargin = 5 * time.Second

// Each run gets its own empty working directory, removed when the round
// ends, so a plugin cannot read or tamper with what an earlier plugin (or
// an earlier round) left behind, and nothing accumulates on disk.
func cleanupProbes() {} // per-run directories clean themselves up

var extSlots = make(chan struct{}, maxConcurrent)

// pluginRejection is one plugin directory that was skipped, and why. The
// reason is the same text the log line carries.
type pluginRejection struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
	// Runtime names the interpreter a script prober needs but this machine
	// does not have (for example "ruby"), so the UI can say "missing
	// runtime" instead of a plain refusal. Empty for other refusals.
	Runtime string `json:"runtime,omitempty"`
	// RuntimeFound/Min/Recommended carry the version story when the
	// interpreter is present but too old (or missing): what this machine
	// has, the oldest the plugin works on, and the recommended version.
	RuntimeFound       string `json:"runtime_found,omitempty"`
	RuntimeMin         string `json:"runtime_min,omitempty"`
	RuntimeRecommended string `json:"runtime_recommended,omitempty"`
}

// missingRuntime is the refusal for a script whose interpreter is absent:
// the plugin is not registered, so its type is not offered, and the status
// API carries the interpreter's name.
type missingRuntime struct {
	runtime     string
	found       string // version on this machine, when it is merely too old
	min         string
	recommended string
}

func (e *missingRuntime) Error() string {
	if e.found != "" {
		return fmt.Sprintf("runtime too old: %s %s is installed, this plugin needs %s or newer (recommended %s)",
			e.runtime, e.found, e.min, e.recommended)
	}
	if e.min != "" {
		return fmt.Sprintf("missing runtime: %s is not installed on this machine (needs %s or newer, recommended %s)",
			e.runtime, e.min, e.recommended)
	}
	return fmt.Sprintf("missing runtime: %s is not installed on this machine", e.runtime)
}

// officialPlugin is one of the probers that ship with fogping (plugins/),
// described for the UI whether or not it is installed here.
type officialPlugin struct {
	Type        string `json:"type"`
	Label       string `json:"label"`
	Icon        string `json:"icon"`
	Language    string `json:"language"`
	DefaultPort int    `json:"default_port"`
	// Runtime is set for the script probers: interpreter, minimum and
	// recommended versions, so the UI can say what the machine needs
	// whether or not the plugin loaded.
	Runtime *runtimeReq `json:"runtime,omitempty"`
}

// pluginStatus is what GET /api/plugins answers: whether external probers
// are on, what loaded, what was refused and why, what is installed on disk
// (loaded or not), and the official set. Note explains a load that never
// got as far as looking at a plugin (the directory missing or untrusted).
type pluginStatus struct {
	Enabled   bool              `json:"enabled"`
	Dir       string            `json:"dir"`
	Loaded    []string          `json:"loaded"`
	Rejected  []pluginRejection `json:"rejected"`
	Installed []string          `json:"installed"`
	Note      string            `json:"note,omitempty"`
	Official  []officialPlugin  `json:"official"`
}

// pluginState is the record loadProbes (or noteProbesDisabled) leaves for
// the status API. Installed is not recorded: it is read from disk when
// asked, so a plugin copied in after start shows up as installed even
// though it loads only at the next start.
var pluginState = struct {
	sync.RWMutex
	enabled  bool
	dir      string
	loaded   []string
	rejected []pluginRejection
	note     string
}{}

// resolveProbesDir finds the probes directory: first next to the fogping
// binary (where the release package ships the official five, so unpacking
// and running from anywhere works), then in the working directory (the
// Docker image links ./probes in /data, and a probes/ of your own there
// replaces the image's). The result is absolute, so the log and
// Settings -> Plugins can say exactly which directory is in use. When
// neither exists the binary's directory is reported: that is where the
// package puts it, and where the "does not exist" note should point.
func resolveProbesDir() string {
	exeDir := ""
	if exe, err := os.Executable(); err == nil {
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		exeDir = filepath.Dir(exe)
	}
	cwd, _ := os.Getwd()
	return resolveProbesDirIn(exeDir, cwd)
}

func resolveProbesDirIn(exeDir, cwd string) string {
	for _, base := range []string{exeDir, cwd} {
		if base == "" {
			continue
		}
		dir := filepath.Join(base, probesDirName)
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			return dir
		}
	}
	if exeDir != "" {
		return filepath.Join(exeDir, probesDirName)
	}
	if cwd != "" {
		return filepath.Join(cwd, probesDirName)
	}
	return probesDirName
}

func recordPluginState(enabled bool, dir string, loaded []string, rejected []pluginRejection, note string) {
	pluginState.Lock()
	defer pluginState.Unlock()
	pluginState.enabled = enabled
	pluginState.dir = dir
	pluginState.loaded = loaded
	pluginState.rejected = rejected
	pluginState.note = note
}

// noteProbesDisabled records that fogping started with --no-probes (or with
// --public-only, which turns probers off). Nothing is loaded, but the status
// API still lists what sits in dir, so the UI can say "installed, not
// enabled" instead of showing nothing.
func noteProbesDisabled(dir string) {
	recordPluginState(false, dir, nil, nil, "")
}

// currentPluginStatus snapshots the recorded state and reads the installed
// directory names from disk.
func currentPluginStatus() pluginStatus {
	pluginState.RLock()
	st := pluginStatus{
		Enabled:  pluginState.enabled,
		Dir:      pluginState.dir,
		Loaded:   append([]string{}, pluginState.loaded...),
		Rejected: append([]pluginRejection{}, pluginState.rejected...),
		Note:     pluginState.note,
		Official: append([]officialPlugin{}, officialPlugins...),
	}
	pluginState.RUnlock()
	if st.Dir == "" {
		st.Dir = resolveProbesDir()
	}
	st.Installed = installedPlugins(st.Dir)
	return st
}

// installedPlugins lists the plugin directories under dir, loaded or not.
// A missing or unreadable dir is simply nothing installed.
func installedPlugins(dir string) []string {
	out := []string{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

// loadProbes registers every valid plugin under dir and logs the rest. It returns
// the types it registered, and records the outcome for GET /api/plugins.
func loadProbes(dir string) []string {
	// The directory holds programs fogping will run, so whoever can write to it can
	// run code as fogping. Refuse a directory that others can write to or that
	// another account owns, rather than load whatever they put there.
	if fi, err := os.Stat(dir); err == nil {
		if why := untrusted(fi); why != "" {
			log.Printf("probes: not loading from %s: the directory is %s", dir, why)
			recordPluginState(true, dir, nil, nil,
				fmt.Sprintf("%s is %s; no plugins loaded", dir, why))
			return nil
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		var note string
		if os.IsNotExist(err) {
			log.Printf("probes: %s/ does not exist; no external probers loaded (the release package ships it; --no-probes turns probers off)", dir)
			note = fmt.Sprintf("%s/ does not exist; no plugins loaded", dir)
		} else {
			log.Printf("probes: cannot read %s: %v", dir, err)
			note = fmt.Sprintf("cannot read %s: %v", dir, err)
		}
		recordPluginState(true, dir, nil, nil, note)
		return nil
	}
	var loaded []string
	var rejected []pluginRejection
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name, err := loadProbe(filepath.Join(dir, e.Name()))
		if err != nil {
			log.Printf("probes: skipping %s: %v", e.Name(), err)
			rej := pluginRejection{Name: e.Name(), Reason: err.Error()}
			var mr *missingRuntime
			if errors.As(err, &mr) {
				rej.Runtime = mr.runtime
				rej.RuntimeFound = mr.found
				rej.RuntimeMin = mr.min
				rej.RuntimeRecommended = mr.recommended
			}
			rejected = append(rejected, rej)
			continue
		}
		loaded = append(loaded, name)
	}
	sort.Strings(loaded)
	recordPluginState(true, dir, loaded, rejected, "")
	if len(loaded) > 0 {
		log.Printf("probes: loaded %s from %s", strings.Join(loaded, ", "), dir)
	} else if len(rejected) == 0 {
		log.Printf("probes: %s holds no plugins; no external probers loaded", dir)
	}
	return loaded
}

// untrusted says why a file or directory cannot be trusted to hold code that
// fogping runs, or "" when it can: writable by group or others, or owned by an
// account other than fogping's own and root.
func untrusted(fi os.FileInfo) string {
	if fi.Mode().Perm()&0o022 != 0 {
		return "writable by group or others"
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Uid != 0 && int(st.Uid) != os.Geteuid() {
		return "owned by another account"
	}
	return ""
}

func loadProbe(dir string) (string, error) {
	m, exe, err := inspectProbe(dir)
	if err != nil {
		return "", err
	}
	if err := registerProber(&prober{
		name:        m.Type,
		label:       m.Label,
		labels:      m.Labels,
		icon:        m.Icon,
		plugin:      true,
		usesPort:    m.UsesPort,
		defaultPort: m.DefaultPort,
		options:     m.Options,
		validate: func(t *TargetCfg) error {
			if !m.UsesPort {
				t.Port = 0
			} else if t.Port < 1 || t.Port > 65535 {
				return fmt.Errorf("%s target needs a port 1-65535", m.Type)
			}
			return nil
		},
		round: func(ctx context.Context, t TargetCfg, packets int, gap, timeout time.Duration) (Round, error) {
			return runExternal(ctx, exe, t, packets, gap, timeout)
		},
	}); err != nil {
		return "", err // refused: the caller logs it and skips this plugin
	}
	return m.Type, nil
}

// inspectProbe applies every rule a plugin directory must meet and returns its
// manifest and the absolute path of its executable, without registering anything.
// loadProbe uses it to load a plugin; --check uses it to report on one.
func inspectProbe(dir string) (*Manifest, string, error) {
	if fi, err := os.Lstat(dir); err != nil {
		return nil, "", err
	} else if why := untrusted(fi); why != "" {
		return nil, "", fmt.Errorf("the directory is %s", why)
	}
	mpath := filepath.Join(dir, manifestFile)
	fi, err := os.Lstat(mpath)
	if err != nil {
		return nil, "", fmt.Errorf("no %s", manifestFile)
	}
	if !fi.Mode().IsRegular() || fi.Size() > maxManifestBytes {
		return nil, "", fmt.Errorf("%s must be a regular file of at most %d bytes", manifestFile, maxManifestBytes)
	}
	raw, err := os.ReadFile(mpath)
	if err != nil {
		return nil, "", err
	}
	m, err := parseManifest(raw)
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", manifestFile, err)
	}
	if _, taken := proberFor(m.Type); taken {
		return nil, "", fmt.Errorf("type %q is already taken", m.Type)
	}
	// The plugin's directory name must match its type, so what is on disk is what
	// the UI shows and nothing can be registered under a surprising name.
	if base := filepath.Base(dir); base != m.Type {
		return nil, "", fmt.Errorf("directory is named %q but the manifest's type is %q", base, m.Type)
	}
	exe, err := filepath.Abs(filepath.Join(dir, probeExecutable))
	if err != nil {
		return nil, "", err
	}
	efi, err := os.Lstat(exe)
	if err != nil {
		return nil, "", fmt.Errorf("no executable file named %q", probeExecutable)
	}
	if !efi.Mode().IsRegular() || efi.Mode().Perm()&0o111 == 0 {
		return nil, "", fmt.Errorf("%q must be a regular file with the execute bit set", probeExecutable)
	}
	if why := untrusted(efi); why != "" {
		return nil, "", fmt.Errorf("%q is %s", probeExecutable, why)
	}
	return m, exe, checkRuntime(exe, m.Runtime)
}

// probePATH is the PATH a prober runs with (runExternal). An interpreter is
// looked for exactly where the run would find it, no wider.
const probePATH = "/usr/local/bin:/usr/bin:/bin"

// checkRuntime refuses a script prober whose interpreter this machine does
// not have, at load time: the type is then not offered at all, instead of
// every round failing to start. When the manifest declares a minimum
// version, the interpreter is asked (--version, two seconds at most) and a
// too-old one is refused the same way, with the versions named so the UI
// can say what to install. A compiled prober (no #! line) needs nothing.
// The check is the same for the official five and third parties.
func checkRuntime(exe string, req *runtimeReq) error {
	interp, ok := shebangInterpreter(exe)
	if !ok {
		return nil // a compiled binary, or nothing to name
	}
	name := filepath.Base(interp)
	if req != nil && req.Interpreter != name {
		return coded(codeBadRuntime, "runtime.interpreter is %q but the #! line runs %q", req.Interpreter, name)
	}
	path := ""
	if strings.Contains(interp, "/") {
		if executableFile(interp) {
			path = interp
		}
	} else {
		for _, dir := range strings.Split(probePATH, ":") {
			if executableFile(filepath.Join(dir, interp)) {
				path = filepath.Join(dir, interp)
				break
			}
		}
	}
	if path == "" {
		mr := &missingRuntime{runtime: name}
		if req != nil {
			mr.min, mr.recommended = req.Min, req.Recommended
		}
		return mr
	}
	if req == nil || req.Min == "" {
		return nil
	}
	found, ok := interpreterVersion(path)
	if !ok {
		return &missingRuntime{runtime: name, found: "unknown", min: req.Min, recommended: req.Recommended}
	}
	min, _ := parseVersion(req.Min)
	got, _ := parseVersion(found)
	if versionLess(got, min) {
		return &missingRuntime{runtime: name, found: found, min: req.Min, recommended: req.Recommended}
	}
	return nil
}

var versionInTextRe = regexp.MustCompile(`[0-9]+\.[0-9]+(\.[0-9]+)?`)

// interpreterVersion asks an interpreter its version: "Python 3.13.5",
// "ruby 3.3.8 ...", "GNU bash, version 5.2.37(1)-release" all carry the
// number as the first x.y[.z] in the --version output.
func interpreterVersion(path string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--version")
	cmd.Env = []string{"PATH=" + probePATH}
	out, err := cmd.Output()
	if err != nil && len(out) == 0 {
		return "", false
	}
	s := versionInTextRe.FindString(string(out))
	if s == "" {
		return "", false
	}
	if _, ok := parseVersion(s); !ok {
		return "", false
	}
	return s, true
}

func executableFile(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir() && fi.Mode().Perm()&0o111 != 0
}

// shebangInterpreter reads a script's #! line and names its interpreter:
// "/usr/bin/python3" as written, or the program after env in
// "#!/usr/bin/env python3" (env's own flags and VAR=value are skipped).
// ok is false when there is no interpreter to check.
func shebangInterpreter(exe string) (string, bool) {
	f, err := os.Open(exe)
	if err != nil {
		return "", false
	}
	defer f.Close()
	head := make([]byte, 256)
	n, _ := f.Read(head)
	line := string(head[:n])
	if !strings.HasPrefix(line, "#!") {
		return "", false
	}
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	fields := strings.Fields(strings.TrimSpace(line[2:]))
	if len(fields) == 0 {
		return "", false // the kernel will refuse it at run time
	}
	if filepath.Base(fields[0]) != "env" {
		return fields[0], true
	}
	for _, a := range fields[1:] {
		if strings.HasPrefix(a, "-") || strings.Contains(a, "=") {
			continue
		}
		return a, true
	}
	return "", false
}

type probeRequest struct {
	Protocol  string         `json:"protocol"`
	Type      string         `json:"type"`
	Host      string         `json:"host"`
	Port      int            `json:"port"`
	Packets   int            `json:"packets"`
	GapMs     int            `json:"gap_ms"`
	TimeoutMs int            `json:"timeout_ms"`
	Options   map[string]any `json:"options"`
}

// runExternal runs one round: the request goes in on standard input, the answer
// comes back on standard output and is judged by parseRoundResult. Nothing is on
// the command line and the environment holds only a fixed PATH, so a value can
// never become part of a shell command line or be read from ps.
func runExternal(ctx context.Context, exe string, t TargetCfg, packets int, gap, timeout time.Duration) (Round, error) {
	var zero Round
	select {
	case extSlots <- struct{}{}:
		defer func() { <-extSlots }()
	case <-ctx.Done():
		return zero, ctx.Err()
	}
	opts := t.Options
	if opts == nil {
		opts = map[string]any{}
	}
	req, err := json.Marshal(probeRequest{Protocol: probeProtocol, Type: t.Type, Host: t.Host, Port: t.Port,
		Packets: packets, GapMs: int(gap / time.Millisecond), TimeoutMs: int(timeout / time.Millisecond), Options: opts})
	if err != nil {
		return zero, err
	}
	deadline := time.Duration(packets)*(gap+timeout) + runMargin
	cctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()

	// The prober is started through fogping itself (probeExec, below), which sets
	// resource limits on its own process and then becomes the prober: the limits
	// apply to that one process and whatever it starts, never to fogping.
	self, err := os.Executable()
	if err != nil {
		return zero, err
	}
	cpu := int(deadline/time.Second) + 1
	workdir, err := os.MkdirTemp("", "fogping-probe-")
	if err != nil {
		return zero, err
	}
	defer os.RemoveAll(workdir)
	cmd := exec.CommandContext(cctx, self, probeExecArg, strconv.Itoa(cpu), exe)
	cmd.Dir = workdir
	cmd.Env = []string{"PATH=" + probePATH}
	cmd.Stdin = bytes.NewReader(req)
	out := &capped{max: maxResultBytes}
	errOut := &capped{max: maxStderrLog}
	cmd.Stdout, cmd.Stderr = out, errOut
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // so the whole tree can be stopped
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second // a child holding the pipes open cannot stall the round

	started := time.Now()
	runErr := cmd.Run()
	// The context kill above only fires on a timeout or a stop. A prober that
	// answers in time can still leave children behind (`sleep 600 &`); they
	// would run on outside the deadline and the extSlots limit, so the whole
	// group goes now. ESRCH (nothing left) is the usual answer.
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	if ctx.Err() != nil {
		return zero, ctx.Err() // the target was stopped
	}
	if cctx.Err() != nil {
		return zero, fmt.Errorf("prober did not answer within %s and was stopped", deadline.Round(time.Second))
	}
	if runErr != nil {
		return zero, fmt.Errorf("prober failed: %v%s", runErr, stderrNote(errOut))
	}
	if out.over {
		return zero, coded(codeBadResult, "result is larger than %d bytes", maxResultBytes)
	}
	r, err := parseRoundResult(out.buf.Bytes(), started.Unix(), packets)
	if err != nil {
		return zero, fmt.Errorf("prober answered badly: %w%s", err, stderrNote(errOut))
	}
	return r, nil
}

func stderrNote(c *capped) string {
	s := strings.Join(strings.Fields(c.buf.String()), " ")
	if s == "" {
		return ""
	}
	return " (stderr: " + s + ")"
}

// capped keeps at most max bytes and notes when more was written, so a prober
// cannot fill memory by printing forever. Writes always succeed: the process is
// not blocked on a full pipe, it is just not believed.
type capped struct {
	buf  bytes.Buffer
	max  int
	over bool
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.max - c.buf.Len(); room < len(p) {
		c.over = true
		if room > 0 {
			c.buf.Write(p[:room])
		}
		return len(p), nil
	}
	return c.buf.Write(p)
}

var _ io.Writer = (*capped)(nil)

// probeExecArg is the hidden first argument that makes fogping act as the launcher
// for one prober run. main checks for it before anything else.
const probeExecArg = "__fogping-probe-exec"

// prSetNoNewPrivs is PR_SET_NO_NEW_PRIVS from <linux/prctl.h>.
const prSetNoNewPrivs = 38

// Limits for one prober process. Generous for any honest prober, fatal to a runaway.
const (
	probeMemBytes  = 1 << 30  // address space: 1 GiB
	probeFileBytes = 16 << 20 // largest file it may write: 16 MiB
	probeOpenFiles = 256      // open files and sockets
)

// probeExec runs in the launcher process: args are the CPU seconds allowed and the
// prober's path. It sets the limits on itself, then replaces itself with the prober
// (same process, same pid, so fogping's deadline and process-group kill still hold).
// It never returns. A limit that cannot be set stops the run: the round is then
// recorded as one that could not be measured.
func probeExec(args []string) {
	fail := func(msg string) {
		fmt.Fprintln(os.Stderr, "fogping probe launcher: "+msg)
		os.Exit(126)
	}
	if len(args) != 2 {
		fail("usage: " + probeExecArg + " CPU-SECONDS PROBER")
	}
	cpu, err := strconv.ParseUint(args[0], 10, 64)
	if err != nil || cpu == 0 {
		fail("bad CPU seconds")
	}
	for _, l := range []struct {
		res int
		max uint64
	}{
		{syscall.RLIMIT_CPU, cpu},
		{syscall.RLIMIT_AS, probeMemBytes},
		{syscall.RLIMIT_FSIZE, probeFileBytes},
		{syscall.RLIMIT_NOFILE, probeOpenFiles},
		{syscall.RLIMIT_CORE, 0}, // no core dumps full of the prober's memory
	} {
		if err := syscall.Setrlimit(l.res, &syscall.Rlimit{Cur: l.max, Max: l.max}); err != nil {
			fail(fmt.Sprintf("cannot set resource limit %d: %v", l.res, err))
		}
	}
	// No new privileges: from here on neither this process nor anything it starts can
	// gain privilege by running a setuid or setgid program, a file with capabilities,
	// or an LSM transition. A prober that is compromised stays an ordinary process of
	// the service account; the usual next step, a setuid binary, is closed. The flag
	// cannot be cleared again, and it is inherited by every child.
	if _, _, errno := syscall.RawSyscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0); errno != 0 {
		fail(fmt.Sprintf("cannot set no_new_privs: %v", errno))
	}
	// The environment is already the prober's (fogping set it to PATH only).
	err = syscall.Exec(args[1], []string{args[1]}, os.Environ())
	fail("cannot start the prober: " + err.Error())
}
