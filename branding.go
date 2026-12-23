package main

// The registered extras that live on the server: a custom header and footer
// line, shown on every page of the web interface, and a custom logo (logo.go;
// docs/REGISTRATION.md). The extra theme is a browser setting and lives in
// static/index.html. The chart background is a browser setting too; the
// server keeps the shared choice (2 free: dark, the original canvas, and
// light; 3 registered: slate, forest, cream).

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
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
	Header  string `json:"header"`
	Footer  string `json:"footer"`
	ChartBg string `json:"chart_bg,omitempty"`
}

// chartBackgrounds are the chart canvas backgrounds; chartBgRegistered lists
// those that come with registration.
var (
	chartBackgrounds  = []string{"dark", "light", "slate", "forest", "cream"}
	chartBgRegistered = []string{"slate", "forest", "cream"}
)

func normalizeChartBg(v string) (string, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" || slices.Contains(chartBackgrounds, v) {
		return v, nil
	}
	return "", fmt.Errorf("chart_bg: must be one of %s", strings.Join(chartBackgrounds, ", "))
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
	b, err := a.store.branding()
	if err != nil {
		internalErr(w, err)
		return
	}
	if a.cfg.Reg.active(time.Now()) {
		v.Branding = b
		_, logo, err := a.store.logo()
		if err != nil {
			internalErr(w, err)
			return
		}
		v.Logo = logoTag(logo)
	} else if !slices.Contains(chartBgRegistered, b.ChartBg) {
		// A free chart background stays without registration; a registered one
		// falls back to the original canvas while keeping the saved choice
		// for when a key returns.
		v.ChartBg = b.ChartBg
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
	rows, err := s.db.Query(`SELECT k, v FROM settings WHERE k IN ('branding.header', 'branding.footer', 'branding.chart_bg')`)
	if err != nil {
		return b, err
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return b, err
		}
		switch k {
		case "branding.header":
			b.Header = v
		case "branding.footer":
			b.Footer = v
		case "branding.chart_bg":
			b.ChartBg = v
		}
	}
	return b, rows.Err()
}

func (s *Store) setBrandingFields(fields map[string]string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for k, v := range fields {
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
			internalErr(w, err)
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

// brandingPatch is PUT /api/branding. Without chart_bg it is the header and
// footer as before; with chart_bg alone it changes only the chart background.
type brandingPatch struct {
	Header  *string `json:"header"`
	Footer  *string `json:"footer"`
	ChartBg *string `json:"chart_bg"`
}

func orEmpty(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func validateBrandingPatch(req brandingPatch, registered bool) (map[string]string, int, error) {
	fields := map[string]string{}
	if req.ChartBg != nil {
		v, err := normalizeChartBg(*req.ChartBg)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		if !registered && slices.Contains(chartBgRegistered, v) {
			return nil, http.StatusForbidden, errNotRegistered
		}
		fields["branding.chart_bg"] = v
	}
	// The header and footer keep their old rule: registered only, and a
	// request without chart_bg sets both, an omitted one as empty.
	lines := req.Header != nil || req.Footer != nil || req.ChartBg == nil
	if lines && !registered {
		return nil, http.StatusForbidden, errNotRegistered
	}
	if lines {
		h, err := normalizeLine("header", orEmpty(req.Header), maxHeaderLen)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		f, err := normalizeLine("footer", orEmpty(req.Footer), maxFooterLen)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		fields["branding.header"], fields["branding.footer"] = h, f
	}
	return fields, 0, nil
}

func (a *webApp) putBranding(w http.ResponseWriter, r *http.Request, _ int64) {
	var req brandingPatch
	if !decodeJSON(w, r, &req) {
		return
	}
	fields, code, err := validateBrandingPatch(req, a.cfg.Reg.active(time.Now()))
	if err != nil {
		jsonErr(w, code, err.Error())
		return
	}
	if err := a.store.setBrandingFields(fields); err != nil {
		internalErr(w, err)
		return
	}
	a.writeBranding(w)
}
