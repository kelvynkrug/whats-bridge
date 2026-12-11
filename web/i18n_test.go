package web

import (
	"bufio"
	"io/fs"
	"regexp"
	"sort"
	"strings"
	"testing"
)

var (
	dictStartRE   = regexp.MustCompile(`^    (\w+): \{$`)
	dictEntryRE   = regexp.MustCompile(`^      '([\w.]+)': (.+?),?$`)
	placeholderRE = regexp.MustCompile(`\{\w+\}`)
	htmlTextRE    = regexp.MustCompile(`data-i18n="([^"]+)"`)
	htmlAttrRE    = regexp.MustCompile(`data-i18n-attr="([^"]+)"`)
	jsCallRE      = regexp.MustCompile(`\bt\('([\w.]+)'\s*[,)]`)
	jsPluralRE    = regexp.MustCompile(`\btn\('([\w.]+)'\s*,`)
)

func readFile(t *testing.T, name string) string {
	t.Helper()
	data, err := fs.ReadFile(FS(), name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(data)
}

// dictionaries reads the string tables of i18n.js: language -> key -> string literal.
func dictionaries(t *testing.T) map[string]map[string]string {
	t.Helper()
	dicts := map[string]map[string]string{}
	lang := ""
	sc := bufio.NewScanner(strings.NewReader(readFile(t, "i18n.js")))
	for sc.Scan() {
		line := sc.Text()
		if m := dictStartRE.FindStringSubmatch(line); m != nil {
			lang = m[1]
			dicts[lang] = map[string]string{}
			continue
		}
		if lang == "" {
			continue
		}
		if strings.HasPrefix(line, "    }") {
			lang = ""
			continue
		}
		if m := dictEntryRE.FindStringSubmatch(line); m != nil {
			if _, dup := dicts[lang][m[1]]; dup {
				t.Errorf("%s: duplicate key %q", lang, m[1])
			}
			dicts[lang][m[1]] = m[2]
		} else if strings.TrimSpace(line) != "" {
			t.Errorf("%s: unparsed dictionary line %q", lang, line)
		}
	}
	return dicts
}

func placeholders(s string) string {
	found := placeholderRE.FindAllString(s, -1)
	sort.Strings(found)
	return strings.Join(found, " ")
}

func TestDictionariesHaveTheSameKeys(t *testing.T) {
	dicts := dictionaries(t)
	en := dicts["en"]
	if len(en) == 0 || len(dicts) < 2 {
		t.Fatalf("expected English and at least one more language, got %d dictionaries", len(dicts))
	}
	for lang, dict := range dicts {
		for key, want := range en {
			got, ok := dict[key]
			if !ok {
				t.Errorf("%s: missing key %q", lang, key)
				continue
			}
			if placeholders(got) != placeholders(want) {
				t.Errorf("%s: key %q has placeholders %q, English has %q", lang, key, placeholders(got), placeholders(want))
			}
		}
		for key := range dict {
			if _, ok := en[key]; !ok {
				t.Errorf("%s: key %q does not exist in English", lang, key)
			}
		}
	}
}

func TestEveryUsedKeyExists(t *testing.T) {
	en := dictionaries(t)["en"]
	check := func(where, key string) {
		if _, ok := en[key]; !ok {
			t.Errorf("%s uses unknown key %q", where, key)
		}
	}

	html := readFile(t, "index.html")
	for _, m := range htmlTextRE.FindAllStringSubmatch(html, -1) {
		check("index.html", m[1])
	}
	for _, m := range htmlAttrRE.FindAllStringSubmatch(html, -1) {
		for _, pair := range strings.Split(m[1], ",") {
			attr, key, ok := strings.Cut(pair, ":")
			if !ok || strings.TrimSpace(attr) == "" {
				t.Errorf("index.html: malformed data-i18n-attr %q", m[1])
				continue
			}
			check("index.html", strings.TrimSpace(key))
		}
	}

	js := readFile(t, "app.js")
	calls := jsCallRE.FindAllStringSubmatch(js, -1)
	if len(calls) == 0 {
		t.Fatal("no t('...') call found in app.js")
	}
	for _, m := range calls {
		check("app.js", m[1])
	}
	for _, m := range jsPluralRE.FindAllStringSubmatch(js, -1) {
		check("app.js", m[1]+".one")
		check("app.js", m[1]+".other")
	}
}

// The dashboard loads the strings before the code that uses them.
func TestIndexLoadsStringsFirst(t *testing.T) {
	html := readFile(t, "index.html")
	i18n := strings.Index(html, `<script src="i18n.js">`)
	app := strings.Index(html, `<script src="app.js">`)
	if i18n < 0 || app < 0 || i18n > app {
		t.Fatalf("index.html must load i18n.js before app.js (i18n at %d, app at %d)", i18n, app)
	}
}
