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
	jsChoiceRE    = regexp.MustCompile(`\bt\([^()]*?\? '([\w.]+)' : '([\w.]+)'`)
	jsDynamicRE   = regexp.MustCompile(`\bt\('([\w.]+\.)' \+`)
	jsMapKeyRE    = regexp.MustCompile(`(?:^|[{,]\s*)'?([\w.]+)'?:`)
	jsAckRE       = regexp.MustCompile(`\['\w+', '([\w.]+)'\]`)
)

// dynamicKeys are the keys app.js builds at runtime: prefix + a key of the named table
// (+ each suffix). A new t('prefix.' + ...) call has to be listed here, so its table is
// checked against the dictionaries.
var dynamicKeys = []struct {
	prefix   string
	table    string
	suffixes []string
	extra    []string
}{
	{prefix: "window.", table: "WINDOWS", suffixes: []string{".range", ".bucket", ".vs"}},
	{prefix: "session.", table: "INSTANCE_STATE"},
	{prefix: "session.", table: "SESSION"},
	{prefix: "gateerr.", table: "GATE_ERRORS"},
	{prefix: "gateerr.RATE_LIMITED.", table: "RATE_SCOPES", extra: []string{"other"}},
	{prefix: "warning.", table: "WARNING_CLASS"},
	{prefix: "stage.", table: "STAGES"},
	{prefix: "media.", table: "MEDIA_ICON"},
	{prefix: "audit.", table: "AUDIT"},
	{prefix: "status.", table: "STATUSES"},
	{prefix: "auto.filter.", table: "AUTO_FILTERS"},
	{prefix: "auto.from.", table: "AUTO_FROM"},
	{prefix: "auto.legend.", table: "AUTO_FROM"},
	{prefix: "auto.hint.", table: "AUTO_FROM"},
	{prefix: "auto.state.", table: "AUTO_STATES"},
}

// tableKeys reads the keys of `var NAME = { ... };` in app.js.
func tableKeys(t *testing.T, js, name string) []string {
	t.Helper()
	m := regexp.MustCompile(`(?s)\n  var ` + name + ` = \{(.*?)\};`).FindStringSubmatch(js)
	if m == nil {
		t.Fatalf("table %s not found in app.js", name)
	}
	var keys []string
	for _, line := range strings.Split(m[1], "\n") {
		for _, k := range jsMapKeyRE.FindAllStringSubmatch(strings.TrimSpace(line), -1) {
			keys = append(keys, k[1])
		}
	}
	if len(keys) == 0 {
		t.Fatalf("table %s has no keys", name)
	}
	return keys
}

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
	choices := jsChoiceRE.FindAllStringSubmatch(js, -1)
	if len(choices) == 0 {
		t.Error("no t(cond ? 'a' : 'b') call found in app.js")
	}
	for _, m := range choices {
		check("app.js", m[1])
		check("app.js", m[2])
	}
	acks := jsAckRE.FindAllStringSubmatch(js, -1)
	if len(acks) == 0 {
		t.Error("no ACKS entry found in app.js")
	}
	for _, m := range acks {
		check("app.js ACKS", m[1])
	}
}

// Keys built at runtime never show up as literals: each table they are built from is
// checked against the dictionaries, and every dynamic call has to be a known one.
func TestEveryDynamicKeyExists(t *testing.T) {
	en := dictionaries(t)["en"]
	js := readFile(t, "app.js")
	known := map[string]bool{}
	for _, d := range dynamicKeys {
		known[d.prefix] = true
		suffixes := d.suffixes
		if len(suffixes) == 0 {
			suffixes = []string{""}
		}
		for _, key := range append(tableKeys(t, js, d.table), d.extra...) {
			for _, suffix := range suffixes {
				if _, ok := en[d.prefix+key+suffix]; !ok {
					t.Errorf("%s has %q, but there is no key %q", d.table, key, d.prefix+key+suffix)
				}
			}
		}
	}
	for _, m := range jsDynamicRE.FindAllStringSubmatch(js, -1) {
		if !known[m[1]] {
			t.Errorf("app.js builds keys with the prefix %q, which dynamicKeys does not list", m[1])
		}
	}
}

// t() returns plain text: markup only works through data-i18n, so a string used from the
// code must not carry tags, which would show up literally.
func TestStringsUsedFromCodeHaveNoMarkup(t *testing.T) {
	dicts := dictionaries(t)
	js := readFile(t, "app.js")
	for _, m := range jsCallRE.FindAllStringSubmatch(js, -1) {
		for lang, dict := range dicts {
			if strings.Contains(dict[m[1]], "<") {
				t.Errorf("%s: key %q is used through t() and has markup", lang, m[1])
			}
		}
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
