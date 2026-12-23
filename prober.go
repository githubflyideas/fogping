package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A prober is one way of measuring a target: ICMP echo, a TCP connect, and later
// whatever an external module adds. This registry is the only place that knows
// which probers exist. Validation, the probe loop, the address shown for a
// target and the targets file all ask it, so adding a prober is one
// registerProber call and nothing else in fogping changes.
type prober struct {
	// name is the target type as stored and as the API speaks it: "icmp".
	name string
	// label is the short name the UI shows: "PING".
	label string
	// labels is label in other languages, keyed by language code. Plugins
	// declare it in their manifest; built-ins leave it to the UI's own texts.
	labels map[string]string
	// icon names the picture the UI shows for this type (probeIcons).
	icon string
	// plugin says an external prober supplied this type, not fogping itself.
	plugin bool
	// defaultPort fills a target's port when it is left 0 (usesPort only).
	defaultPort int
	// fileName is the type in a netping-targets file ("ping" for icmp), so files
	// stay readable by pingping. Defaults to name.
	fileName string
	// usesPort says the target has a meaningful port field.
	usesPort bool
	// options declares the settings this prober takes beyond the core fields
	// (options.go). The editor form, validation, storage and the targets file all
	// follow from it.
	options []optionSpec
	// validate checks and normalises the fields only this prober cares about.
	// The fields every target has (name, host, pace, interval) are checked by
	// normalizeTarget for all of them.
	validate func(t *TargetCfg) error
	// round measures the target once: packets probes, gap apart, each waiting at
	// most timeout. ctx is cancelled when the target stops.
	round func(ctx context.Context, t TargetCfg, packets int, gap, timeout time.Duration) (Round, error)
}

// The built-in probers' names. Everything else spells a type through these.
const (
	typeICMP = "icmp"
	typeTCP  = "tcp"
)

var (
	// regMu guards probers and order. They are filled while fogping starts, but
	// nothing should depend on that staying true.
	regMu   sync.RWMutex
	probers = map[string]*prober{}
	order   []string // registration order: the order the UI lists types in
)

// registerProber adds a prober. Names are unique, and its option declarations must
// be valid. A prober that breaks either rule is refused with an error and nothing
// is registered: whoever supplied it (a plugin directory, a mistake in our own
// source) can never stop fogping from starting.
func registerProber(p *prober) error {
	if err := validateSpecs(p.options); err != nil {
		return fmt.Errorf("prober %s: %w", p.name, err)
	}
	// The same display rules a manifest is held to (manifest.go), so a Go
	// prober cannot register what a plugin would be refused for.
	if p.icon != "" && !probeIcons[p.icon] {
		return fmt.Errorf("prober %s: %w", p.name, coded(codeBadIcon, "icon %q is not a known icon", p.icon))
	}
	if err := validateLabels(p.labels, maxLabelLen); err != nil {
		return fmt.Errorf("prober %s: %w", p.name, err)
	}
	if p.defaultPort < 0 || p.defaultPort > 65535 || (p.defaultPort != 0 && !p.usesPort) {
		return fmt.Errorf("prober %s: %w", p.name, coded(codeBadDefaultPort, "default_port must be 0 or 1-65535 and needs uses_port"))
	}
	regMu.Lock()
	defer regMu.Unlock()
	if p.fileName == "" {
		p.fileName = p.name
	}
	if _, dup := probers[p.name]; dup {
		return fmt.Errorf("prober %q is already registered", p.name)
	}
	if p.label == "" {
		p.label = strings.ToUpper(p.name)
	}
	probers[p.name] = p
	order = append(order, p.name)
	return nil
}

// registerBuiltin registers a prober that is part of fogping's own source. A
// failure here is a bug of ours (tests make sure it cannot ship), never a user's
// mistake, and it still must not stop fogping from starting: the type is left out,
// the reason is logged, and everything else runs.
func registerBuiltin(p *prober) {
	if err := registerProber(p); err != nil {
		log.Printf("ERROR: built-in probe type not available: %v", err)
	}
}

// The five official probers. Their manifests in plugins/ declare the same
// label, icon and default port; a test keeps the two in step.
var officialPlugins = []officialPlugin{
	{Type: "dns", Label: "DNS", Icon: "globe", Language: "Python", DefaultPort: 53, Runtime: &runtimeReq{Interpreter: "python3", Min: "3.6", Recommended: "3.15"}},
	{Type: "ldap", Label: "LDAP", Icon: "directory", Language: "Go", DefaultPort: 389},
	{Type: "smtp", Label: "SMTP", Icon: "mail", Language: "Ruby", DefaultPort: 25, Runtime: &runtimeReq{Interpreter: "ruby", Min: "2.5", Recommended: "4.0"}},
	{Type: "ssh", Label: "SSH", Icon: "terminal", Language: "Bash", DefaultPort: 22, Runtime: &runtimeReq{Interpreter: "bash", Min: "5.0", Recommended: "5.3", Note: "GNU coreutils (timeout, sed, head)"}},
	{Type: "traceroute", Label: "TRACE", Icon: "route", Language: "Rust", DefaultPort: 0},
}

// probeTypeInfo is what the UI needs to list and edit a type. The plugin
// fields are omitted for built-ins, which the UI already knows.
type probeTypeInfo struct {
	Type        string            `json:"type"`
	Label       string            `json:"label"`
	Labels      map[string]string `json:"labels,omitempty"`
	Icon        string            `json:"icon,omitempty"`
	Plugin      bool              `json:"plugin,omitempty"`
	UsesPort    bool              `json:"uses_port"`
	DefaultPort int               `json:"default_port,omitempty"`
	Options     []optionSpec      `json:"options"`
}

func probeTypes() []probeTypeInfo {
	regMu.RLock()
	defer regMu.RUnlock()
	out := make([]probeTypeInfo, 0, len(order))
	for _, n := range order {
		p := probers[n]
		var labels map[string]string
		if len(p.labels) > 0 {
			labels = make(map[string]string, len(p.labels))
			for k, v := range p.labels {
				labels[k] = v
			}
		}
		out = append(out, probeTypeInfo{Type: p.name, Label: p.label, Labels: labels,
			Icon: p.icon, Plugin: p.plugin, UsesPort: p.usesPort, DefaultPort: p.defaultPort,
			Options: append([]optionSpec{}, p.options...)})
	}
	return out
}

// unregisterProber removes a prober. Only tests need it: in the program the
// registry is filled at start and never shrinks.
func unregisterProber(name string) {
	regMu.Lock()
	defer regMu.Unlock()
	delete(probers, name)
	for i, n := range order {
		if n == name {
			order = append(order[:i:i], order[i+1:]...)
			break
		}
	}
}

func proberFor(typ string) (*prober, bool) {
	regMu.RLock()
	defer regMu.RUnlock()
	p, ok := probers[typ]
	return p, ok
}

// proberForFile finds a prober by the type a targets file uses, or by its own
// name, ignoring case.
func proberForFile(fileType string) (*prober, bool) {
	regMu.RLock()
	defer regMu.RUnlock()
	ft := strings.ToLower(strings.TrimSpace(fileType))
	for _, p := range probers {
		if ft == p.fileName || ft == p.name {
			return p, true
		}
	}
	return nil, false
}

// proberNames lists the types for error messages, e.g. "icmp|tcp".
func proberNames(file bool) string {
	regMu.RLock()
	defer regMu.RUnlock()
	var names []string
	for _, p := range probers {
		if file {
			names = append(names, p.fileName)
		} else {
			names = append(names, p.name)
		}
	}
	sort.Strings(names)
	return strings.Join(names, "|")
}

// targetAddr is the address a target is shown with: host, or host:port for a
// prober that uses a port.
func targetAddr(t TargetCfg) string {
	if t.Type == typeHTTP {
		return httpURL(t)
	}
	if p, ok := proberFor(t.Type); ok && p.usesPort {
		return net.JoinHostPort(t.Host, strconv.Itoa(t.Port))
	}
	return t.Host
}

func init() {
	registerBuiltin(&prober{
		name:     typeICMP,
		label:    "PING",
		fileName: "ping",
		validate: func(t *TargetCfg) error {
			t.Port = 0
			return nil
		},
		round: func(ctx context.Context, t TargetCfg, packets int, gap, timeout time.Duration) (Round, error) {
			return icmpRound(ctx, t.Host, packets, gap, timeout)
		},
	})
	registerBuiltin(&prober{
		name:     typeTCP,
		usesPort: true,
		validate: func(t *TargetCfg) error {
			if t.Port < 1 || t.Port > 65535 {
				return fmt.Errorf("tcp target needs a port 1-65535")
			}
			return nil
		},
		round: func(ctx context.Context, t TargetCfg, packets int, gap, timeout time.Duration) (Round, error) {
			return tcpRound(ctx, t.Host, t.Port, packets, gap, timeout)
		},
	})
	registerHTTP()
}
