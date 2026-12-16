package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The fixed test key pair of fogping-pro's license package (seed 0..31). The
// golden key below is the one its TestGoldenKey signs: the two must agree.
const (
	testLicensePub = "A6EHv/POEL4dcN0Y50vAmWfk1jCbpQ1fHdyGZBJVMbg="
	goldenLicense  = "FPK1.eyJ2IjoxLCJpZCI6IjAxMjM0NTY3ODlhYmNkZWYiLCJsaWNlbnNlZSI6IkV4YW1wbGUgTmV0d29ya3MiLCJub2RlcyI6MTAsImlzc3VlZCI6MTc2NTg0MzIwMCwiZXhwaXJlcyI6MH0.LFGDcReKBArYmqimEakGqA9hHp3dr0hTV5SHtmlgjRXkCU1puYS7v5CcUgT0KQleGfK1JMPlGlujvaK3EubdBA"
)

var testLicenseKeys = []string{testLicensePub}

func testSigner() ed25519.PrivateKey {
	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = byte(i)
	}
	return ed25519.NewKeyFromSeed(seed)
}

// signLicense makes a key the way fogping-keys does, without its checks, so
// tests can sign payloads that break the rules.
func signLicense(priv ed25519.PrivateKey, l any) string {
	body, _ := json.Marshal(l)
	signed := licensePrefix + b64url.EncodeToString(body)
	return signed + "." + b64url.EncodeToString(ed25519.Sign(priv, []byte(signed)))
}

func testLicense(nodes int, expires int64) License {
	return License{V: 1, ID: "00000000000000aa", Licensee: "Test NOC", Nodes: nodes, Issued: time.Now().Add(-time.Hour).Unix(), Expires: expires}
}

func TestGoldenKey(t *testing.T) {
	if pub := base64.StdEncoding.EncodeToString(testSigner().Public().(ed25519.PublicKey)); pub != testLicensePub {
		t.Fatalf("test key pair changed: %s", pub)
	}
	l, err := parseLicense("\n "+goldenLicense+" \n", testLicenseKeys)
	want := License{V: 1, ID: "0123456789abcdef", Licensee: "Example Networks", Nodes: 10, Issued: 1765843200}
	if err != nil || l != want {
		t.Fatalf("golden key: %+v %v", l, err)
	}
}

func TestParseLicenseRefuses(t *testing.T) {
	priv := testSigner()
	_, other, _ := ed25519.GenerateKey(nil)
	good := signLicense(priv, testLicense(10, 0))
	dot := strings.LastIndexByte(good, '.')
	richer := signLicense(priv, testLicense(1000, 0))
	cases := map[string]struct{ key, want string }{
		"another signer":  {signLicense(other, testLicense(10, 0)), "signature"},
		"payload swapped": {richer[:strings.LastIndexByte(richer, '.')] + good[dot:], "signature"},
		"too long":        {good + strings.Repeat("A", licenseMaxLen), "too long"},
		"wrong prefix":    {"FPK2" + good[4:], "not a fogping"},
		"no dot":          {licensePrefix + "abc", "damaged"},
		"bad base64":      {good[:8] + "*" + good[9:], "damaged"},
		"short signature": {good[:len(good)-4], "damaged"},
		"newer format":    {signLicense(priv, License{V: 2, ID: "00000000000000aa", Licensee: "x", Nodes: 10, Issued: 1}), "newer"},
		"bad id":          {signLicense(priv, License{V: 1, ID: "XYZ", Licensee: "x", Nodes: 10, Issued: 1}), "id"},
		"upper-case id":   {signLicense(priv, License{V: 1, ID: "0123456789ABCDEF", Licensee: "x", Nodes: 10, Issued: 1}), "id"},
		"no licensee":     {signLicense(priv, License{V: 1, ID: "00000000000000aa", Licensee: " ", Nodes: 10, Issued: 1}), "licensee"},
		"long licensee":   {signLicense(priv, License{V: 1, ID: "00000000000000aa", Licensee: strings.Repeat("x", 129), Nodes: 10, Issued: 1}), "licensee"},
		"control char":    {signLicense(priv, License{V: 1, ID: "00000000000000aa", Licensee: "a\tb", Nodes: 10, Issued: 1}), "licensee"},
		"3 nodes":         {signLicense(priv, License{V: 1, ID: "00000000000000aa", Licensee: "x", Nodes: 3, Issued: 1}), "node count"},
		"too many nodes":  {signLicense(priv, License{V: 1, ID: "00000000000000aa", Licensee: "x", Nodes: 10001, Issued: 1}), "node count"},
		"no issued":       {signLicense(priv, License{V: 1, ID: "00000000000000aa", Licensee: "x", Nodes: 10}), "dates"},
		"expires first":   {signLicense(priv, License{V: 1, ID: "00000000000000aa", Licensee: "x", Nodes: 10, Issued: 5, Expires: 5}), "dates"},
		"not json": {func() string {
			s := licensePrefix + b64url.EncodeToString([]byte("[1]"))
			return s + "." + b64url.EncodeToString(ed25519.Sign(priv, []byte(s)))
		}(), "unreadable"},
	}
	for name, c := range cases {
		if _, err := parseLicense(c.key, testLicenseKeys); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want an error about %q", name, err, c.want)
		}
	}
	if _, err := parseLicense(good, nil); err != errNoLicenseKeys {
		t.Errorf("a build without public keys: %v", err)
	}
	// The limits themselves are accepted, and any of several keys verifies.
	edge := License{V: 1, ID: "00000000000000aa", Licensee: strings.Repeat("é", 128), Nodes: 10000, Issued: 1, Expires: 2}
	otherPub := base64.StdEncoding.EncodeToString(other.Public().(ed25519.PublicKey))
	if l, err := parseLicense(signLicense(priv, edge), []string{"not base64!", otherPub, testLicensePub}); err != nil || l != edge {
		t.Errorf("edge key during a rotation: %+v %v", l, err)
	}
	if _, err := parseLicense(signLicense(priv, testLicense(maxFreeNodes+1, 0)), testLicenseKeys); err != nil {
		t.Errorf("smallest useful key: %v", err)
	}
}

func TestRegistrationLifecycle(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	r := loadRegistration(dir, testLicenseKeys)
	if r.active(now) || r.nodeLimit(now) != maxFreeNodes || !r.info(now).Available || r.describe(now) != "" {
		t.Fatalf("fresh: %+v", r.info(now))
	}
	if loadRegistration(dir, nil).info(now).Available {
		t.Fatal("a build without public keys says registration is available")
	}
	var none *Registration
	if none.active(now) || none.nodeLimit(now) != maxFreeNodes || none.info(now).Available {
		t.Fatal("nil registration")
	}

	key := signLicense(testSigner(), testLicense(12, 0))
	if _, err := r.install(" "+key+"\n", now); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(dir, licenseFileName))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("key file: %v %v", fi, err)
	}
	if !r.active(now) || r.nodeLimit(now) != 12 || !strings.Contains(r.describe(now), "up to 12") {
		t.Fatalf("installed: %+v", r.info(now))
	}
	// A restart reads it back.
	r2 := loadRegistration(dir, testLicenseKeys)
	if i := r2.info(now); !i.Registered || i.Licensee != "Test NOC" || i.Nodes != 12 || i.NodeLimit != 12 {
		t.Fatalf("after restart: %+v", i)
	}
	// Installing an expired key changes nothing.
	old := testLicense(50, now.Add(-time.Minute).Unix())
	old.Issued = now.Add(-time.Hour).Unix()
	if _, err := r.install(signLicense(testSigner(), old), now); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expired install: %v", err)
	}
	if r.nodeLimit(now) != 12 {
		t.Fatal("a refused install changed the key")
	}
	if _, err := r.install("FPK1.nonsense", now); err == nil || r.nodeLimit(now) != 12 {
		t.Fatal("a bad key replaced a good one")
	}

	// Expiry: the limit falls back, the key is still shown as expired.
	exp := testLicense(20, now.Add(time.Hour).Unix())
	r.install(signLicense(testSigner(), exp), now)
	later := now.Add(2 * time.Hour)
	if r.active(later) || r.nodeLimit(later) != maxFreeNodes {
		t.Fatal("an expired key still counts")
	}
	if i := r.info(later); !i.Expired || i.Registered || i.Nodes != 20 || !strings.Contains(r.describe(later), "expired") {
		t.Fatalf("expired info: %+v", i)
	}
	if !r.active(time.Unix(exp.Expires-1, 0)) || r.active(time.Unix(exp.Expires, 0)) {
		t.Fatal("expiry boundary")
	}

	if err := r.remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, licenseFileName)); !os.IsNotExist(err) || r.active(now) || r.info(now).ID != "" {
		t.Fatal("remove left the key")
	}
	if err := r.remove(); err != nil {
		t.Fatalf("removing twice: %v", err)
	}

	// A damaged file is reported and ignored.
	os.WriteFile(filepath.Join(dir, licenseFileName), []byte(key[:40]), 0o600)
	r3 := loadRegistration(dir, testLicenseKeys)
	if r3.active(now) || !strings.Contains(r3.info(now).Problem, licenseFileName) || !strings.Contains(r3.describe(now), "not used") {
		t.Fatalf("damaged file: %+v", r3.info(now))
	}
	// A good install clears the problem.
	r3.install(key, now)
	if r3.info(now).Problem != "" {
		t.Fatal("problem kept after a good install")
	}
}

// The node limit follows the registration, and only joins are counted.
func TestNodeLimitFollowsRegistration(t *testing.T) {
	h := newClusterHarness(t)
	code := h.code(t, `{"uses":10}`)
	for _, n := range []string{"a", "b"} {
		if _, err := h.join(t, n, code); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.join(t, "c", code); err == nil || !strings.Contains(err.Error(), "without registration") {
		t.Fatalf("4th node unregistered: %v", err)
	}
	h.reg.install(signLicense(testSigner(), testLicense(maxFreeNodes+1, 0)), time.Now())
	if _, err := h.join(t, "c", code); err != nil {
		t.Fatalf("4th node registered for 4: %v", err)
	}
	if _, err := h.join(t, "d", code); err == nil || !strings.Contains(err.Error(), "registration key allows") {
		t.Fatalf("5th node: %v", err)
	}
	resp := h.call(t, "GET", "/api/cluster", "")
	var info struct {
		NodeLimit int `json:"node_limit"`
	}
	json.NewDecoder(resp.Body).Decode(&info)
	if info.NodeLimit != maxFreeNodes+1 {
		t.Fatalf("node_limit %d", info.NodeLimit)
	}
	// Without the key the 3 followers stay; only new joins are refused.
	h.reg.remove()
	if nodes, _ := h.leader.clusterNodes(); len(nodes) != 3 {
		t.Fatalf("nodes after removing the key: %d", len(nodes))
	}
	if _, err := h.join(t, "e", code); err == nil {
		t.Fatal("a join beyond the free limit after the key was removed")
	}
}

func TestRegistrationAndBrandingAPI(t *testing.T) {
	s := newTestStore(t)
	run := NewRunner(ProbeCfg{IntervalSec: 3600, Packets: 1, TimeoutMs: 50}, s, NewDetector(s))
	reg := loadRegistration(t.TempDir(), testLicenseKeys)
	h := newMux(&Config{Editable: true, Reg: reg}, s, run, nil)

	if w := apiCall(h, "PUT", "/api/branding", `{"header":"Acme","footer":""}`, "", ""); w.Code != 403 || !strings.Contains(w.Body.String(), "registration") {
		t.Fatalf("branding unregistered: %d %s", w.Code, w.Body)
	}
	if w := apiCall(h, "PUT", "/api/registration", `{"key":"FPK1.x.y"}`, "", ""); w.Code != 400 {
		t.Fatalf("bad key: %d", w.Code)
	}
	if w := apiCall(h, "PUT", "/api/registration", `{"key":"`+goldenLicense+`"}`, "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"registered":true`) {
		t.Fatalf("install: %d %s", w.Code, w.Body)
	}
	if w := apiCall(h, "GET", "/api/registration", "", "", ""); !strings.Contains(w.Body.String(), `"licensee":"Example Networks"`) || !strings.Contains(w.Body.String(), `"node_limit":10`) {
		t.Fatalf("GET registration: %s", w.Body)
	}
	if w := apiCall(h, "PUT", "/api/branding", `{"header":"  Acme NOC · Tokyo  ","footer":"Call +81 3 0000 0000"}`, "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"header":"Acme NOC · Tokyo"`) {
		t.Fatalf("branding: %d %s", w.Code, w.Body)
	}
	for name, b := range map[string]string{
		"two lines":   `{"header":"a\nb","footer":""}`,
		"long header": `{"header":"` + strings.Repeat("x", maxHeaderLen+1) + `","footer":""}`,
		"long footer": `{"header":"","footer":"` + strings.Repeat("x", maxFooterLen+1) + `"}`,
		"unknown":     `{"header":"","logo":"x"}`,
	} {
		if w := apiCall(h, "PUT", "/api/branding", b, "", ""); w.Code != 400 {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	if w := apiCall(h, "PUT", "/api/branding", `{"header":"`+strings.Repeat("é", maxHeaderLen)+`","footer":""}`, "", ""); w.Code != 200 {
		t.Errorf("header at the limit: %d", w.Code)
	}
	apiCall(h, "PUT", "/api/branding", `{"header":"Acme","footer":"Foot"}`, "", "")
	if w := apiCall(h, "GET", "/api/branding", "", "", ""); w.Body.String() != "{\"header\":\"Acme\",\"footer\":\"Foot\",\"logo\":\"\"}\n" {
		t.Fatalf("GET branding: %q", w.Body)
	}

	// Unregistered, the branding is hidden but kept for when it comes back.
	if w := apiCall(h, "DELETE", "/api/registration", "", "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"registered":false`) {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
	if w := apiCall(h, "GET", "/api/branding", "", "", ""); strings.Contains(w.Body.String(), "Acme") {
		t.Fatalf("branding shown unregistered: %s", w.Body)
	}
	apiCall(h, "PUT", "/api/registration", `{"key":"`+goldenLicense+`"}`, "", "")
	if w := apiCall(h, "GET", "/api/branding", "", "", ""); !strings.Contains(w.Body.String(), "Acme") {
		t.Fatalf("branding lost: %s", w.Body)
	}

	// Read-only instances install nothing.
	ro := newMux(&Config{Reg: reg}, s, run, nil)
	if w := apiCall(ro, "PUT", "/api/registration", `{"key":"`+goldenLicense+`"}`, "", ""); w.Code != 403 {
		t.Fatalf("install without --edit: %d", w.Code)
	}
	if w := apiCall(ro, "DELETE", "/api/registration", "", "", ""); w.Code != 403 {
		t.Fatalf("remove without --edit: %d", w.Code)
	}
}

func TestCheckReportsRegistration(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	if c := checkRegistration(dir, testLicenseKeys, now); c.err != nil || !strings.Contains(c.detail, "not registered") || !c.warnOnly {
		t.Fatalf("none: %+v", c)
	}
	r := loadRegistration(dir, testLicenseKeys)
	r.install(signLicense(testSigner(), testLicense(8, now.Add(time.Hour).Unix())), now)
	if c := checkRegistration(dir, testLicenseKeys, now); c.err != nil || !strings.Contains(c.detail, "up to 8") {
		t.Fatalf("registered: %+v", c)
	}
	if c := checkRegistration(dir, testLicenseKeys, now.Add(2*time.Hour)); c.err == nil || !strings.Contains(c.err.Error(), "expired") {
		t.Fatalf("expired: %+v", c)
	}
	if c := checkRegistration(dir, nil, now); c.err == nil || !strings.Contains(c.err.Error(), "unregistered") {
		t.Fatalf("a build that cannot verify: %+v", c)
	}
}

// The public keys fogping ships: well-formed, distinct, and not the test key,
// so a build never trusts keys anyone can sign with.
func TestShippedLicenseKeys(t *testing.T) {
	if len(licenseKeys) < 2 {
		t.Fatalf("want the signing key and at least one spare, have %d", len(licenseKeys))
	}
	seen := map[string]bool{}
	for _, k := range append([]string{}, testLicenseKeys...) {
		seen[k] = true
	}
	for _, k := range licenseKeys {
		raw, err := base64.StdEncoding.DecodeString(k)
		if err != nil || len(raw) != ed25519.PublicKeySize {
			t.Errorf("%q is not an ed25519 public key: %v", k, err)
		}
		if seen[k] {
			t.Errorf("%q is listed twice, or is the test key", k)
		}
		seen[k] = true
	}
	// The golden key is signed with the test key: the shipped keys refuse it.
	if _, err := parseLicense(goldenLicense, licenseKeys); err == nil {
		t.Fatal("the shipped keys accept a key signed with the test key")
	}
}
