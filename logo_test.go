package main

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func testImage(t *testing.T, format string, w, h int) []byte {
	t.Helper()
	img := image.NewPaletted(image.Rect(0, 0, w, h), color.Palette{color.White, color.Black})
	var b bytes.Buffer
	var err error
	switch format {
	case "png":
		err = png.Encode(&b, img)
	case "jpeg":
		err = jpeg.Encode(&b, img, nil)
	case "gif":
		err = gif.Encode(&b, img, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func logoCall(h http.Handler, method string, body []byte, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://127.0.0.1:8518/api/branding/logo", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/octet-stream")
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestCheckLogo(t *testing.T) {
	for _, f := range []string{"png", "jpeg", "gif"} {
		ct, err := checkLogo(testImage(t, f, 200, 40))
		if err != nil || ct != "image/"+f {
			t.Errorf("%s: %q %v", f, ct, err)
		}
	}
	if _, err := checkLogo(testImage(t, "png", maxLogoSide, 1)); err != nil {
		t.Errorf("at the side limit: %v", err)
	}
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
	big := append(testImage(t, "png", 10, 10), make([]byte, maxLogoBytes)...)
	for name, b := range map[string][]byte{
		"empty":     nil,
		"svg":       svg,
		"text":      []byte("hello"),
		"too wide":  testImage(t, "png", maxLogoSide+1, 1),
		"too tall":  testImage(t, "gif", 1, maxLogoSide+1),
		"too large": big,
		"truncated": testImage(t, "png", 50, 50)[:20],
	} {
		if _, err := checkLogo(b); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := checkLogo(big); !strings.Contains(err.Error(), "256 KB") {
		t.Errorf("too large says why: %v", err)
	}
}

func TestLogoAPI(t *testing.T) {
	s := newTestStore(t)
	run := NewRunner(ProbeCfg{IntervalSec: 3600, Packets: 1, TimeoutMs: 50}, s, NewDetector(s))
	reg := loadRegistration(t.TempDir(), testLicenseKeys)
	h := newMux(&Config{Editable: true, Reg: reg}, s, run, nil)
	logo := testImage(t, "png", 160, 32)

	// Unregistered: the wordmark is fixed.
	if w := logoCall(h, "PUT", logo); w.Code != 403 || !strings.Contains(w.Body.String(), "registration") {
		t.Fatalf("logo unregistered: %d %s", w.Code, w.Body)
	}
	if w := logoCall(h, "GET", nil); w.Code != 404 {
		t.Fatalf("GET logo unregistered: %d", w.Code)
	}

	apiCall(h, "PUT", "/api/registration", `{"key":"`+goldenLicense+`"}`, "", "")
	if w := logoCall(h, "GET", nil); w.Code != 404 || !strings.Contains(w.Body.String(), "no custom logo is set") {
		t.Fatalf("GET logo, none set: %d %s", w.Code, w.Body)
	}
	if w := logoCall(h, "PUT", []byte("<svg/>")); w.Code != 400 {
		t.Fatalf("svg: %d", w.Code)
	}
	if w := logoCall(h, "PUT", append(logo, make([]byte, maxLogoBytes)...)); w.Code != 413 {
		t.Fatalf("too large: %d", w.Code)
	}
	w := logoCall(h, "PUT", logo)
	tag := logoTag(logo)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"logo":"`+tag+`"`) || len(tag) != 16 {
		t.Fatalf("PUT logo: %d %s", w.Code, w.Body)
	}
	if w := apiCall(h, "GET", "/api/branding", "", "", ""); !strings.Contains(w.Body.String(), `"logo":"`+tag+`"`) {
		t.Fatalf("branding has no logo tag: %s", w.Body)
	}
	w = logoCall(h, "GET", nil)
	if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), logo) {
		t.Fatalf("GET logo: %d, %d bytes", w.Code, w.Body.Len())
	}
	for k, v := range map[string]string{
		"Content-Type":            "image/png",
		"X-Content-Type-Options":  "nosniff",
		"Content-Security-Policy": "default-src 'none'; frame-ancestors 'none'",
		"ETag":                    `"` + tag + `"`,
		"Cache-Control":           "private, no-cache",
	} {
		if got := w.Header().Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	if w := logoCall(h, "GET", nil, "If-None-Match", `"`+tag+`"`); w.Code != 304 || w.Body.Len() != 0 {
		t.Fatalf("If-None-Match: %d", w.Code)
	}
	if w := logoCall(h, "GET", nil, "If-None-Match", `"other"`); w.Code != 200 {
		t.Fatalf("stale If-None-Match: %d", w.Code)
	}
	// A new logo replaces it and changes the tag.
	jpg := testImage(t, "jpeg", 64, 64)
	if w := logoCall(h, "PUT", jpg); w.Code != 200 || !strings.Contains(w.Body.String(), logoTag(jpg)) {
		t.Fatalf("replace: %d %s", w.Code, w.Body)
	}
	if w := logoCall(h, "GET", nil); w.Header().Get("Content-Type") != "image/jpeg" || !bytes.Equal(w.Body.Bytes(), jpg) {
		t.Fatalf("replaced logo: %s", w.Header().Get("Content-Type"))
	}

	// Without registration it is hidden, and kept.
	apiCall(h, "DELETE", "/api/registration", "", "", "")
	if w := logoCall(h, "GET", nil); w.Code != 404 {
		t.Fatalf("logo shown unregistered: %d", w.Code)
	}
	if w := apiCall(h, "GET", "/api/branding", "", "", ""); !strings.Contains(w.Body.String(), `"logo":""`) {
		t.Fatalf("tag unregistered: %s", w.Body)
	}
	apiCall(h, "PUT", "/api/registration", `{"key":"`+goldenLicense+`"}`, "", "")
	if w := logoCall(h, "GET", nil); w.Code != 200 {
		t.Fatalf("logo lost: %d", w.Code)
	}

	// Removing needs --edit, not registration.
	ro := newMux(&Config{Reg: reg}, s, run, nil)
	if w := logoCall(ro, "DELETE", nil); w.Code != 403 {
		t.Fatalf("delete without --edit: %d", w.Code)
	}
	if w := logoCall(ro, "PUT", logo); w.Code != 403 {
		t.Fatalf("put without --edit: %d", w.Code)
	}
	apiCall(h, "DELETE", "/api/registration", "", "", "")
	if w := logoCall(h, "DELETE", nil); w.Code != 200 {
		t.Fatalf("delete unregistered: %d %s", w.Code, w.Body)
	}
	apiCall(h, "PUT", "/api/registration", `{"key":"`+goldenLicense+`"}`, "", "")
	if w := logoCall(h, "GET", nil); w.Code != 404 {
		t.Fatalf("logo after delete: %d", w.Code)
	}
}
