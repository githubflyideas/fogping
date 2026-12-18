package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The six README/UI languages ship in population order, every UI
// dictionary carries the full English key set, and each README carries
// the logo and the switcher.
func TestSixLanguagesComplete(t *testing.T) {
	langs := []string{"en", "zh", "es", "ar", "fr", "ru", "ja"}
	b, err := os.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(b)
	if !strings.Contains(html, "const LANGS = ['en', 'zh', 'es', 'ar', 'fr', 'ru', 'ja'];") {
		t.Error("LANGS order changed")
	}
	keys := func(lang string) map[string]bool {
		start := strings.Index(html, "\n  "+lang+": {")
		if start < 0 {
			t.Fatalf("dictionary %s missing", lang)
		}
		rest := html[start:]
		end := strings.Index(rest, "\n  },")
		block := rest[:end]
		out := map[string]bool{}
		for _, m := range regexp.MustCompile(`(?m)(?:^|[,{]\s*)([A-Za-z_][A-Za-z0-9_]*):`).FindAllStringSubmatch(block, -1) {
			out[m[1]] = true
		}
		delete(out, lang)
		return out
	}
	en := keys("en")
	for _, l := range langs[1:] {
		got := keys(l)
		for k := range en {
			if !got[k] {
				t.Errorf("%s dictionary missing key %s", l, k)
			}
		}
	}
	readmes := map[string]string{"en": "README.md", "zh": "README.zh-CN.md", "es": "README.es.md",
		"ar": "README.ar.md", "fr": "README.fr.md", "ru": "README.ru.md"}
	for l, f := range readmes {
		rb, err := os.ReadFile(f)
		if err != nil {
			t.Errorf("%s README: %v", l, err)
			continue
		}
		if !strings.Contains(string(rb), "docs/brand/fogping-logo-light.png") {
			t.Errorf("%s README missing logo", l)
		}
		for _, other := range readmes {
			if other != f && !strings.Contains(string(rb), other) {
				t.Errorf("%s README switcher missing %s", l, other)
			}
		}
	}
}
