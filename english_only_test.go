package main

// English-only guard (rule set 2026-12-16): code, comments, pull requests
// and the changelog are written in English only.
//
// What is checked:
//   - Go comments (parsed with go/parser, so string literals are exempt)
//   - JavaScript and CSS comments, including the inline script and style
//     blocks in HTML pages (string, template-literal and regex literal
//     contents are exempt)
//   - HTML comments
//   - Shell, YAML and Python files in full (developer-facing scripts and
//     CI configuration have no localized strings)
//   - Markdown files in full: README, docs, CHANGELOG and the pull
//     request template
//
// What is deliberately exempt, because it is product data rather than
// code or documentation prose:
//   - Localized UI strings: the language packs in static/i18n.js and
//     i18n/strings.json, and localized strings in Go/HTML source
//   - static/echarts.min.js, a vendored third-party bundle
//   - Sample data and test fixtures in string literals

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

// englishOnlyAllowedFiles are whole files exempt from the check, with the
// reason recorded next to each entry.
var englishOnlyAllowedFiles = map[string]string{
	// Vendored third-party bundle; not our prose to translate.
	"static/echarts.min.js": "vendored bundle",
	// Localized UI language pack: product data.
	"static/i18n.js": "localized UI strings",
}

func hasCJK(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) ||
			unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) {
			return true
		}
	}
	return false
}

// jsCSSComments returns the comment texts in JavaScript or CSS source.
// String, template-literal and regex-literal contents are skipped, so
// localized product strings never count as comments. For CSS only block
// comments exist; line comments are a JavaScript feature.
func jsCSSComments(src string, lineComments bool) []string {
	var comments []string
	runes := []rune(src)
	n := len(runes)
	// prev is the last significant (non-space) rune outside literals;
	// it decides whether a slash starts a regex or is division.
	prev := rune(0)
	// tplDepth tracks ${ } nesting inside template literals.
	var tplDepth []int
	i := 0
	for i < n {
		c := runes[i]
		if len(tplDepth) > 0 && tplDepth[len(tplDepth)-1] == 0 {
			// Inside template-literal text until ` or ${.
			switch {
			case c == '\\':
				i += 2
			case c == '`':
				tplDepth = tplDepth[:len(tplDepth)-1]
				prev = '`'
				i++
			case c == '$' && i+1 < n && runes[i+1] == '{':
				tplDepth[len(tplDepth)-1] = 1
				prev = '{'
				i += 2
			default:
				i++
			}
			continue
		}
		switch {
		case c == '/' && i+1 < n && runes[i+1] == '*':
			end := i + 2
			for end+1 < n && !(runes[end] == '*' && runes[end+1] == '/') {
				end++
			}
			if end+1 < n {
				comments = append(comments, string(runes[i:end+2]))
				i = end + 2
			} else {
				comments = append(comments, string(runes[i:]))
				i = n
			}
		case lineComments && c == '/' && i+1 < n && runes[i+1] == '/':
			end := i
			for end < n && runes[end] != '\n' {
				end++
			}
			comments = append(comments, string(runes[i:end]))
			i = end
		case c == '\'' || c == '"':
			i++
			for i < n && runes[i] != c && runes[i] != '\n' {
				if runes[i] == '\\' {
					i++
				}
				i++
			}
			i++ // closing quote (or the newline)
			prev = c
		case c == '`':
			tplDepth = append(tplDepth, 0)
			i++
		case c == '{' && len(tplDepth) > 0:
			tplDepth[len(tplDepth)-1]++
			prev = c
			i++
		case c == '}' && len(tplDepth) > 0:
			tplDepth[len(tplDepth)-1]--
			prev = c
			i++
		case lineComments && c == '/' && regexCanStart(prev):
			// Regex literal: skip to the closing slash, honouring
			// escapes and character classes.
			i++
			inClass := false
			for i < n && runes[i] != '\n' {
				switch runes[i] {
				case '\\':
					i++
				case '[':
					inClass = true
				case ']':
					inClass = false
				case '/':
					if !inClass {
						goto regexDone
					}
				}
				i++
			}
		regexDone:
			i++ // closing slash
			for i < n && runes[i] >= 'a' && runes[i] <= 'z' {
				i++ // flags
			}
			prev = '/'
		default:
			if c != ' ' && c != '\t' && c != '\r' && c != '\n' {
				prev = c
			}
			i++
		}
	}
	return comments
}

// regexCanStart reports whether a slash after prev can open a regex
// literal rather than being a division operator.
func regexCanStart(prev rune) bool {
	switch prev {
	case 0, '(', ',', '=', ':', '[', '!', '&', '|', '?', '{', '}', ';',
		'+', '-', '*', '%', '<', '>', '^', '~':
		return true
	}
	return false
}

func htmlComments(src string) []string {
	var comments []string
	for {
		start := strings.Index(src, "<!--")
		if start < 0 {
			return comments
		}
		src = src[start+4:]
		end := strings.Index(src, "-->")
		if end < 0 {
			return append(comments, src)
		}
		comments = append(comments, src[:end])
		src = src[end+3:]
	}
}

func TestEnglishOnlyCommentsAndDocs(t *testing.T) {
	root := "."
	var problems []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if info.IsDir() {
			if rel == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if _, ok := englishOnlyAllowedFiles[rel]; ok {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(rel))
		switch ext {
		case ".go", ".js", ".css", ".html", ".sh", ".yml", ".yaml", ".py", ".md":
		default:
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		src := string(data)
		switch ext {
		case ".go":
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, path, data, parser.ParseComments)
			if err != nil {
				return err
			}
			for _, group := range file.Comments {
				for _, comment := range group.List {
					if hasCJK(comment.Text) {
						pos := fset.Position(comment.Pos())
						problems = append(problems, rel+":"+strconv.Itoa(pos.Line)+": Go comment: "+strings.TrimSpace(comment.Text))
					}
				}
			}
		case ".js", ".css":
			for _, comment := range jsCSSComments(src, ext == ".js") {
				if hasCJK(comment) {
					problems = append(problems, rel+": comment: "+strings.TrimSpace(comment))
				}
			}
		case ".html":
			// HTML comments plus the inline script/style comments.
			comments := append(htmlComments(src), jsCSSComments(src, true)...)
			for _, comment := range comments {
				if hasCJK(comment) {
					problems = append(problems, rel+": comment: "+strings.TrimSpace(comment))
				}
			}
		default: // .sh, .yml, .yaml, .py, .md: whole file
			for i, line := range strings.Split(src, "\n") {
				if !hasCJK(line) {
					continue
				}
				problems = append(problems, rel+":"+strconv.Itoa(i+1)+": "+strings.TrimSpace(line))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) > 0 {
		t.Errorf("non-English text in code comments, scripts or docs (localized UI strings and sample data are exempt; see the allowlist in this file):\n%s",
			strings.Join(problems, "\n"))
	}
}

// The scanner must not mistake localized strings, template literals or
// regex literals for comments, and must still see real comments.
func TestEnglishOnlyScanner(t *testing.T) {
	src := "const a='中文 // 不是注释'; const b=\"日本語 /* x */\";\n" +
		"const c=`模板 ${a} // x`;\n" +
		"const re=/中文|成功/g; const d=1/2; // real comment\n" +
		"/* block 注释 */ const e='x';\n"
	comments := jsCSSComments(src, true)
	if len(comments) != 2 {
		t.Fatalf("want 2 comments, got %d: %q", len(comments), comments)
	}
	if hasCJK(comments[0]) {
		t.Errorf("line comment wrongly flagged: %q", comments[0])
	}
	if !hasCJK(comments[1]) {
		t.Errorf("block comment with CJK not detected: %q", comments[1])
	}
	css := ".a{content:'中文'} /* 注释 */ .b{color:red}"
	if got := jsCSSComments(css, false); len(got) != 1 || !hasCJK(got[0]) {
		t.Errorf("css comments = %q", got)
	}
	if got := htmlComments("<p>中文</p><!-- 注释 --><p>x</p>"); len(got) != 1 || !hasCJK(got[0]) {
		t.Errorf("html comments = %q", got)
	}
}
