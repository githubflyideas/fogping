package main

// The custom logo, a registered extra (docs/REGISTRATION.md). It replaces the
// FOGPING wordmark in the web interface's top bar while registered; without
// registration the wordmark is fixed. Stored in the settings table as
// "<content type>;<base64>", like the header and footer.

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // registers the decoder image.DecodeConfig uses
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	maxLogoBytes = 256 << 10
	maxLogoSide  = 2048
	logoSetting  = "branding.logo"
)

// Only raster formats: an SVG can carry script.
var logoTypes = map[string]string{"png": "image/png", "jpeg": "image/jpeg", "gif": "image/gif"}

// checkLogo returns the content type of b, a PNG, JPEG or GIF of at most
// maxLogoBytes and maxLogoSide pixels a side.
func checkLogo(b []byte) (string, error) {
	if len(b) > maxLogoBytes {
		return "", fmt.Errorf("the logo is larger than %d KB", maxLogoBytes>>10)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(b))
	ct, ok := logoTypes[format]
	if err != nil || !ok {
		return "", errors.New("the logo must be a PNG, JPEG or GIF image")
	}
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width > maxLogoSide || cfg.Height > maxLogoSide {
		return "", fmt.Errorf("the logo is %d × %d pixels; at most %d a side", cfg.Width, cfg.Height, maxLogoSide)
	}
	if _, _, err := image.Decode(bytes.NewReader(b)); err != nil {
		return "", errors.New("the logo image is damaged or incomplete")
	}
	return ct, nil
}

// logo returns the stored logo; nil when there is none.
func (s *Store) logo() (ct string, b []byte, err error) {
	var v string
	err = s.db.QueryRow(`SELECT v FROM settings WHERE k = ?`, logoSetting).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	ct, enc, _ := strings.Cut(v, ";")
	b, err = base64.StdEncoding.DecodeString(enc)
	return ct, b, err
}

func (s *Store) setLogo(ct string, b []byte) error {
	_, err := s.db.Exec(`INSERT INTO settings(k, v) VALUES(?, ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v`,
		logoSetting, ct+";"+base64.StdEncoding.EncodeToString(b))
	return err
}

func (s *Store) deleteLogo() error {
	_, err := s.db.Exec(`DELETE FROM settings WHERE k = ?`, logoSetting)
	return err
}

// logoTag names a logo's content, so the page can ask for a new one when it
// changes; empty for none.
func logoTag(b []byte) string {
	if b == nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

func (a *webApp) registerLogo(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/branding/logo", a.guard(a.getLogo))
	mux.HandleFunc("PUT /api/branding/logo", a.write(a.putLogo))
	// Removing needs no registration: it only takes something away.
	mux.HandleFunc("DELETE /api/branding/logo", a.write(func(w http.ResponseWriter, r *http.Request, _ int64) {
		if err := a.store.deleteLogo(); err != nil {
			jsonErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		a.writeBranding(w)
	}))
}

func (a *webApp) getLogo(w http.ResponseWriter, r *http.Request) {
	if !a.cfg.Reg.active(time.Now()) {
		jsonErr(w, http.StatusNotFound, "no custom logo: it comes with registration")
		return
	}
	ct, b, err := a.store.logo()
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if len(b) == 0 {
		jsonErr(w, http.StatusNotFound, "no custom logo is set")
		return
	}
	tag := `"` + logoTag(b) + `"`
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'none'; "+frameOnlyCSP) // opened on its own, it runs nothing
	h.Set("Cache-Control", "private, no-cache")
	h.Set("ETag", tag)
	if etagMatch(r.Header.Get("If-None-Match"), tag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Type", ct)
	h.Set("Content-Length", strconv.Itoa(len(b)))
	w.Write(b)
}

func (a *webApp) putLogo(w http.ResponseWriter, r *http.Request, _ int64) {
	if !a.cfg.Reg.active(time.Now()) {
		jsonErr(w, http.StatusForbidden, errNotRegistered.Error())
		return
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxLogoBytes))
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		jsonErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("the logo is larger than %d KB", maxLogoBytes>>10))
		return
	}
	if err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ct, err := checkLogo(b)
	if err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := a.store.setLogo(ct, b); err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	a.writeBranding(w)
}

func etagMatch(header, etag string) bool {
	for _, part := range strings.Split(header, ",") {
		p := strings.TrimSpace(part)
		p = strings.TrimPrefix(p, "W/")
		if p == etag {
			return true
		}
	}
	return false
}
