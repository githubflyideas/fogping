package main

// The registered extras that live on the server: a custom header and footer
// line, shown on every page of the web interface, and a custom logo (logo.go;
// docs/REGISTRATION.md). The extra theme is a browser setting and lives in
// static/index.html.

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxHeaderLen = 120
	maxFooterLen = 240
)

// Branding is GET/PUT /api/branding. Plain text: the page shows it as text,
// never as markup.
type Branding struct {
	Header string `json:"header"`
	Footer string `json:"footer"`
}

// brandingView is what GET /api/branding returns: the text, and the custom
// logo's tag (empty for none), which changes with the logo.
type brandingView struct {
	Branding
	Logo string `json:"logo"`
}

// writeBranding answers with the branding as shown now: empty while not
// registered.
func (a *webApp) writeBranding(w http.ResponseWriter) {
	v := brandingView{}
	if a.cfg.Reg.active(time.Now()) {
		var err error
		if v.Branding, err = a.store.branding(); err != nil {
			jsonErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		_, b, err := a.store.logo()
		if err != nil {
			jsonErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		v.Logo = logoTag(b)
	}
	writeJSON(w, v)
}

func normalizeLine(field, v string, max int) (string, error) {
	v = strings.TrimSpace(v)
	if utf8.RuneCountInString(v) > max || !utf8.ValidString(v) || strings.ContainsFunc(v, unicode.IsControl) {
		return "", fmt.Errorf("%s: at most %d characters on one line", field, max)
	}
	return v, nil
}

func (s *Store) branding() (Branding, error) {
	var b Branding
	rows, err := s.db.Query(`SELECT k, v FROM settings WHERE k IN ('branding.header', 'branding.footer')`)
	if err != nil {
		return b, err
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return b, err
		}
		if k == "branding.header" {
			b.Header = v
		} else {
			b.Footer = v
		}
	}
	return b, rows.Err()
}

func (s *Store) setBranding(b Branding) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for k, v := range map[string]string{"branding.header": b.Header, "branding.footer": b.Footer} {
		if _, err := tx.Exec(`INSERT INTO settings(k, v) VALUES(?, ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v`, k, v); err != nil {
			return err
		}
	}
	return tx.Commit()
}

var errNotRegistered = errors.New("the custom logo, header and footer come with registration (Settings, Registration)")

func (a *webApp) registerRegistration(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/registration", a.guard(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, a.cfg.Reg.info(time.Now()))
	}))
	mux.HandleFunc("PUT /api/registration", a.write(a.installRegistration))
	mux.HandleFunc("DELETE /api/registration", a.write(func(w http.ResponseWriter, r *http.Request, _ int64) {
		if a.cfg.Reg == nil {
			jsonErr(w, http.StatusNotFound, "no registration key is installed")
			return
		}
		if err := a.cfg.Reg.remove(); err != nil {
			jsonErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, a.cfg.Reg.info(time.Now()))
	}))
	// Branding shows only while registered, so an expired key takes it away
	// without deleting what was typed.
	mux.HandleFunc("GET /api/branding", a.guard(func(w http.ResponseWriter, r *http.Request) { a.writeBranding(w) }))
	mux.HandleFunc("PUT /api/branding", a.write(a.putBranding))
	a.registerLogo(mux)
}

func (a *webApp) installRegistration(w http.ResponseWriter, r *http.Request, _ int64) {
	var body struct {
		Key string `json:"key"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if a.cfg.Reg == nil {
		jsonErr(w, http.StatusInternalServerError, "registration is not set up on this instance")
		return
	}
	l, err := a.cfg.Reg.install(body.Key, time.Now())
	if err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	log.Printf("registration: installed key %s for %q (%d nodes)", l.ID, l.Licensee, l.Nodes)
	writeJSON(w, a.cfg.Reg.info(time.Now()))
}

func (a *webApp) putBranding(w http.ResponseWriter, r *http.Request, _ int64) {
	if !a.cfg.Reg.active(time.Now()) {
		jsonErr(w, http.StatusForbidden, errNotRegistered.Error())
		return
	}
	var b Branding
	if !decodeJSON(w, r, &b) {
		return
	}
	var err error
	if b.Header, err = normalizeLine("header", b.Header, maxHeaderLen); err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if b.Footer, err = normalizeLine("footer", b.Footer, maxFooterLen); err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := a.store.setBranding(b); err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	a.writeBranding(w)
}
