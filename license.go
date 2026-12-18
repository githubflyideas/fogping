package main

// Registration (docs/REGISTRATION.md). A registration key raises the cluster
// node limit and turns on the registered extras: one more theme, a custom
// logo, header and footer (the Buy me a coffee settings tab becomes Style and
// branding). Keys are made by the
// fogping-keys tool, which holds the private key; fogping verifies them
// offline with the public keys below.
//
// A key is one line: "FPK1." base64url(payload JSON) "." base64url(ed25519
// signature of everything before the last dot). The format is shared with
// fogping-pro's license package; TestGoldenKey in both repositories pins it.

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// licenseKeys are the public keys that sign registration keys, base64. A key
// signed by any of them is accepted. The first signs now; the others are
// spares, shipped ahead so a rotation needs no new release (fogping-pro,
// docs/KEYS.md).
var licenseKeys = []string{
	"IUFIKId5vzXBmlEHPdgcBzBYTThBdkAStOWEtER02OU=", // issuing-1
	"RgueFsnQmpX7ALnNH66jZZLAm+EKGz60TsiitNRNkFk=", // issuing-2, spare
	"maIuR1PYfIhEoH9QAvuWfqShoY4vsV5bHtRo0ctZDks=", // issuing-3, spare
}

const (
	licensePrefix   = "FPK1."
	licenseFileName = "fogping.license"
	licenseMinNodes = maxFreeNodes + 1 // a key for fewer nodes would add nothing
	licenseMaxNodes = 10000
	licenseMaxLen   = 4096
)

// License is what a registration key says.
type License struct {
	V        int    `json:"v"`
	ID       string `json:"id"`
	Licensee string `json:"licensee"`
	Nodes    int    `json:"nodes"`   // cluster nodes, the leader included
	Issued   int64  `json:"issued"`  // unix seconds
	Expires  int64  `json:"expires"` // unix seconds; 0: never
}

func (l License) check() error {
	switch {
	case l.V != 1:
		return fmt.Errorf("made for a newer fogping (format %d)", l.V)
	case len(l.ID) != 16 || strings.Trim(l.ID, "0123456789abcdef") != "":
		return errors.New("its id is malformed")
	case strings.TrimSpace(l.Licensee) == "" || utf8.RuneCountInString(l.Licensee) > 128 ||
		strings.ContainsFunc(l.Licensee, unicode.IsControl):
		return errors.New("its licensee is malformed")
	case l.Nodes < licenseMinNodes || l.Nodes > licenseMaxNodes:
		return fmt.Errorf("its node count %d is outside %d to %d", l.Nodes, licenseMinNodes, licenseMaxNodes)
	case l.Issued <= 0 || (l.Expires != 0 && l.Expires <= l.Issued):
		return errors.New("its dates are malformed")
	}
	return nil
}

func (l License) expired(now time.Time) bool { return l.Expires != 0 && now.Unix() >= l.Expires }

var b64url = base64.RawURLEncoding

var errNoLicenseKeys = errors.New("this build of fogping cannot verify registration keys (it carries no public key)")

// parseLicense verifies key against keys and returns what it says. An
// expired key is returned without error: it is genuine, only no longer valid.
func parseLicense(key string, keys []string) (License, error) {
	var l License
	key = strings.TrimSpace(key)
	switch {
	case len(keys) == 0:
		return l, errNoLicenseKeys
	case len(key) > licenseMaxLen:
		return l, errors.New("too long to be a registration key")
	case !strings.HasPrefix(key, licensePrefix):
		return l, errors.New("not a fogping registration key (those start with " + licensePrefix + ")")
	}
	i := strings.LastIndexByte(key, '.')
	if i < len(licensePrefix) {
		return l, errors.New("the key is damaged: paste all of it, on one line")
	}
	signed := key[:i]
	body, err1 := b64url.DecodeString(signed[len(licensePrefix):])
	sig, err2 := b64url.DecodeString(key[i+1:])
	if err1 != nil || err2 != nil || len(sig) != ed25519.SignatureSize {
		return l, errors.New("the key is damaged: paste all of it, on one line")
	}
	if !verifiedByAny(keys, []byte(signed), sig) {
		return l, errors.New("the key's signature does not match: it was not issued for fogping, or it was altered")
	}
	if err := json.Unmarshal(body, &l); err != nil {
		return l, fmt.Errorf("the key is signed but unreadable: %v", err)
	}
	if err := l.check(); err != nil {
		return l, fmt.Errorf("the key is signed but %v", err)
	}
	return l, nil
}

func verifiedByAny(keys []string, msg, sig []byte) bool {
	for _, k := range keys {
		pub, err := base64.StdEncoding.DecodeString(k)
		if err == nil && len(pub) == ed25519.PublicKeySize && ed25519.Verify(ed25519.PublicKey(pub), msg, sig) {
			return true
		}
	}
	return false
}

// Registration is this host's registration state: the installed key, if any.
// Its methods are safe on a nil *Registration (unregistered).
type Registration struct {
	mu      sync.Mutex
	dir     string
	keys    []string
	lic     *License
	problem string // why an installed file is not used
}

// loadRegistration reads the key file in dir, if there is one. A file that
// does not verify is reported, not fatal: fogping runs unregistered.
func loadRegistration(dir string, keys []string) *Registration {
	r := &Registration{dir: dir, keys: keys}
	b, err := os.ReadFile(filepath.Join(dir, licenseFileName))
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		r.problem = err.Error()
	default:
		if l, err := parseLicense(string(b), keys); err != nil {
			r.problem = licenseFileName + ": " + err.Error()
		} else {
			r.lic = &l
		}
	}
	return r
}

// active tells whether a valid, unexpired key is installed.
func (r *Registration) active(now time.Time) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lic != nil && !r.lic.expired(now)
}

// nodeLimit is the most nodes a cluster may have now, the leader included.
// Only joins are counted against it: nodes already in never stop.
func (r *Registration) nodeLimit(now time.Time) int {
	if r == nil {
		return maxFreeNodes
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lic == nil || r.lic.expired(now) {
		return maxFreeNodes
	}
	return r.lic.Nodes
}

// install verifies key and keeps it: in the data directory, then in memory.
// An expired key is refused: installing it would change nothing.
func (r *Registration) install(key string, now time.Time) (License, error) {
	if r == nil {
		return License{}, errors.New("registration is not configured")
	}
	l, err := parseLicense(key, r.keys)
	if err != nil {
		return l, err
	}
	if l.expired(now) {
		return l, fmt.Errorf("this key expired on %s", time.Unix(l.Expires, 0).UTC().Format("2006-01-02"))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := writeFileAtomic(filepath.Join(r.dir, licenseFileName), []byte(strings.TrimSpace(key)+"\n"), 0o600); err != nil {
		return l, err
	}
	r.lic, r.problem = &l, ""
	return l, nil
}

// remove deletes the installed key.
func (r *Registration) remove() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := os.Remove(filepath.Join(r.dir, licenseFileName)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	r.lic, r.problem = nil, ""
	return nil
}

// describe is the startup log line; empty when there is nothing to say.
func (r *Registration) describe(now time.Time) string {
	i := r.info(now)
	switch {
	case i.Problem != "":
		return "registration: not used: " + i.Problem
	case i.Expired:
		return fmt.Sprintf("registration: key %s for %q has expired; running unregistered", i.ID, i.Licensee)
	case i.Registered:
		return fmt.Sprintf("registration: registered to %q, up to %d cluster nodes", i.Licensee, i.Nodes)
	}
	return ""
}

// registrationInfo is GET /api/registration.
type registrationInfo struct {
	Available  bool   `json:"available"`  // this build can verify keys
	Registered bool   `json:"registered"` // a valid, unexpired key is installed
	NodeLimit  int    `json:"node_limit"`
	ID         string `json:"id,omitempty"`
	Licensee   string `json:"licensee,omitempty"`
	Nodes      int    `json:"nodes,omitempty"`
	Issued     int64  `json:"issued,omitempty"`
	Expires    int64  `json:"expires,omitempty"` // 0 or absent: never
	Expired    bool   `json:"expired,omitempty"`
	Problem    string `json:"problem,omitempty"`
}

func (r *Registration) info(now time.Time) registrationInfo {
	out := registrationInfo{Available: r != nil && len(r.keys) > 0, NodeLimit: maxFreeNodes}
	if r == nil {
		return out
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out.Problem = r.problem
	if l := r.lic; l != nil {
		out.ID, out.Licensee, out.Nodes, out.Issued, out.Expires = l.ID, l.Licensee, l.Nodes, l.Issued, l.Expires
		out.Expired = l.expired(now)
		if !out.Expired {
			out.Registered = true
			out.NodeLimit = l.Nodes
		}
	}
	return out
}

// writeFileAtomic writes b to path through a temporary file in the same
// directory, so a crash leaves the old file or the new one.
func writeFileAtomic(path string, b []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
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
	return os.Rename(tmp.Name(), path)
}
