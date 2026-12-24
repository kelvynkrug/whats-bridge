package mcp

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// unreachableCodes are daemon codes no wa_* tool can receive, so they need no action, as
// are the AUTOREPLY_* codes of the /auto routes. A new code goes in errorActions unless
// only a route outside allowedRoutes raises it.
var unreachableCodes = map[string]string{
	"NOT_PAIRING":      "only POST /session/pair-code",
	"SEND_IN_PROGRESS": "only POST /chats/:jid/forget",
	"TOO_MANY_STREAMS": "only GET /events",
}

// statusCell matches the HTTP status column, blank in rows that point to another table.
var statusCell = regexp.MustCompile(`^( \d{3})? \|`)

var errorCode = regexp.MustCompile(`^[A-Z]+(_[A-Z]+)*$`)

// errorCodeArg is the position of the code in the constructors of an error.
var errorCodeArg = map[string]int{
	"New": 0, "BadRequest": 0, "NotFound": 0, "Conflict": 0, "Forbidden": 0,
	"TooManyRequests": 0, "Unavailable": 0, "autoRefusal": 1,
}

func selectorPackage(sel *ast.SelectorExpr, ok bool) (string, bool) {
	if !ok {
		return "", false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok {
		return "", false
	}
	return id.Name, true
}

// codeParameters lists the functions that receive the code from their callers. Each one
// must be in errorCodeArg, so the callers are the ones checked.
func codeParameters(file *ast.File) map[string]bool {
	out := map[string]bool{}
	for _, d := range file.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok {
			continue
		}
		for _, field := range fn.Type.Params.List {
			for _, name := range field.Names {
				if name.Name == "code" {
					out[fn.Name.Name] = true
				}
			}
		}
	}
	return out
}

// buildsError tells whether the function calls a constructor of apperr.
func buildsError(file *ast.File, fn string) bool {
	found := false
	for _, d := range file.Decls {
		if f, ok := d.(*ast.FuncDecl); ok && f.Name.Name == fn && f.Body != nil {
			ast.Inspect(f.Body, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					sel, ok := call.Fun.(*ast.SelectorExpr)
					if x, _ := selectorPackage(sel, ok); x == "apperr" {
						if _, ok := errorCodeArg[sel.Sel.Name]; ok {
							found = true
						}
					}
				}
				return true
			})
		}
	}
	return found
}

// codesInSource returns every error code written in the non-test Go files under dir, with
// one position each. A code that is not a literal must come from a variable called `code`
// assigned from literals, or the scan fails instead of missing it.
func codesInSource(t *testing.T, dir string) map[string]string {
	t.Helper()
	codes := map[string]string{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		if filepath.Base(filepath.Dir(path)) == "apperr" {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		for fn := range codeParameters(file) {
			if _, ok := errorCodeArg[fn]; !ok && buildsError(file, fn) {
				t.Errorf("%s: %s builds an error from a `code` parameter; add it to errorCodeArg so its callers are checked", path, fn)
			}
		}
		add := func(e ast.Expr) bool {
			lit, ok := e.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return false
			}
			if code, _ := strconv.Unquote(lit.Value); errorCode.MatchString(code) {
				codes[code] = fset.Position(lit.Pos()).String()
			}
			return true
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				name := ""
				switch f := n.Fun.(type) {
				case *ast.SelectorExpr:
					if x, ok := f.X.(*ast.Ident); ok && x.Name == "apperr" {
						name = f.Sel.Name
					}
				case *ast.Ident:
					if f.Name == "autoRefusal" {
						name = f.Name
					}
				}
				if i, ok := errorCodeArg[name]; ok && len(n.Args) > i && !add(n.Args[i]) {
					if id, ok := n.Args[i].(*ast.Ident); !ok || id.Name != "code" {
						t.Errorf("%s: write the error code as a literal, or in a variable called `code`, so its action can be checked", fset.Position(n.Pos()))
					}
				}
			case *ast.CompositeLit:
				sel, ok := n.Type.(*ast.SelectorExpr)
				if x, isIdent := selectorPackage(sel, ok); !isIdent || x != "apperr" || sel.Sel.Name != "Error" {
					return true
				}
				for _, el := range n.Elts {
					if kv, ok := el.(*ast.KeyValueExpr); ok {
						if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Code" && !add(kv.Value) {
							t.Errorf("%s: write the error code as a literal, so its action can be checked", fset.Position(kv.Pos()))
						}
					}
				}
			case *ast.KeyValueExpr:
				if k, ok := n.Key.(*ast.Ident); ok && k.Name == "Code" {
					add(n.Value)
				}
			case *ast.AssignStmt:
				for i, l := range n.Lhs {
					if id, ok := l.(*ast.Ident); ok && id.Name == "code" && i < len(n.Rhs) {
						add(n.Rhs[i])
					}
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return codes
}

func unreachable(code string) bool {
	return unreachableCodes[code] != "" || strings.HasPrefix(code, "AUTOREPLY_")
}

// TestEveryErrorCodeHasAnAction: an error without an action leaves the agent guessing, and
// a guess here is a repeated send or a message to the wrong person.
func TestEveryErrorCodeHasAnAction(t *testing.T) {
	codes := codesInSource(t, "..")
	if len(codes) < 40 {
		t.Fatalf("found only %d error codes: the scan is broken", len(codes))
	}
	for code, pos := range codes {
		if code == "RATE_LIMITED" || errorActions[code] != "" || unreachable(code) {
			continue
		}
		t.Errorf("%s: %s has no action. Add it to errorActions in internal/mcp/actions.go, saying what the agent must do next", pos, code)
	}
	for code := range errorActions {
		if codes[code] == "" {
			t.Errorf("errorActions has %s, which no code raises: remove it", code)
		}
	}
}

// constants returns the string constants of a Go file whose names match prefix.
func constants(t *testing.T, path, prefix string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range regexp.MustCompile(`(?m)^\s*`+prefix+`\w+\s*=\s*"(\w+)"`).FindAllStringSubmatch(string(raw), -1) {
		out = append(out, m[1])
	}
	if len(out) == 0 {
		t.Fatalf("no %s constants found in %s", prefix, path)
	}
	return out
}

func checkActions(t *testing.T, path, prefix, table string, actions map[string]string) {
	t.Helper()
	names := constants(t, path, prefix)
	for _, name := range names {
		if actions[name] == "" {
			t.Errorf("%s: %q has no action. Add it to %s in internal/mcp/actions.go", path, name, table)
		}
	}
	if len(names) != len(actions) {
		t.Errorf("%s has %d %s constants and %s has %d entries: remove the stale ones", path, len(names), prefix, table, len(actions))
	}
}

func TestEveryRateLimitScopeHasAnAction(t *testing.T) {
	checkActions(t, "../send/gate.go", "Scope", "rateLimitActions", rateLimitActions)
}

func TestEveryMediaErrorHasAnAction(t *testing.T) {
	checkActions(t, "../media/processor.go", "Code", "mediaActions", mediaActions)
}

// TestErrorCodesAreDocumented keeps docs/http-api.md and the code in step, both ways, and
// checks that docs/agents.md only names codes and tools that exist.
func TestErrorCodesAreDocumented(t *testing.T) {
	codes := codesInSource(t, "..")
	// Raised by this server, not by the HTTP API.
	for _, own := range []string{"BAD_REQUEST", "CONNECTION_REFUSED", "MISSING_FIELDS", "NO_TOKEN", "TIMEOUT"} {
		if codes[own] == "" {
			t.Errorf("%s no longer exists: remove it from this test", own)
		}
		delete(codes, own)
	}
	api, err := os.ReadFile("../../docs/http-api.md")
	if err != nil {
		t.Fatal(err)
	}
	documented := map[string]bool{}
	for _, line := range strings.Split(string(api), "\n") {
		cell, rest, ok := strings.Cut(strings.TrimPrefix(line, "| "), " |")
		if !ok || !statusCell.MatchString(rest) {
			continue // not a row of an error table, whose second column is the HTTP status
		}
		for _, m := range regexp.MustCompile("`([A-Z]+(?:_[A-Z]+)*)`").FindAllStringSubmatch(cell, -1) {
			documented[m[1]] = true
		}
	}
	for code, pos := range codes {
		if !documented[code] {
			t.Errorf("%s: %s is not in docs/http-api.md; add a row to its error table", pos, code)
		}
	}
	for code := range documented {
		if codes[code] == "" && mediaActions[code] == "" {
			t.Errorf("docs/http-api.md documents %s, which no code raises", code)
		}
	}
	_, media, ok := strings.Cut(string(api), "\n### Media errors\n")
	if !ok {
		t.Fatal("docs/http-api.md lost its Media errors section")
	}
	media, _, _ = strings.Cut(media, "\n## ")
	mediaRows := map[string]bool{}
	for _, m := range regexp.MustCompile("(?m)^\\| (`[^|]*`) \\|").FindAllStringSubmatch(media, -1) {
		for _, c := range regexp.MustCompile("`([A-Z_]+)`").FindAllStringSubmatch(m[1], -1) {
			mediaRows[c[1]] = true
			if mediaActions[c[1]] == "" {
				t.Errorf("docs/http-api.md documents the media error %s, which no code raises", c[1])
			}
		}
	}
	for code := range mediaActions {
		if !mediaRows[code] {
			t.Errorf("media error %s is not in the Media errors table of docs/http-api.md", code)
		}
	}

	guide, err := os.ReadFile("../../docs/agents.md")
	if err != nil {
		t.Fatal(err)
	}
	list, err := connect(t, newServer(Options{BaseURL: "http://127.0.0.1:1", Token: "tok"})).ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	tools := map[string]bool{}
	for _, tool := range list.Tools {
		tools[tool.Name] = true
	}
	for _, name := range regexp.MustCompile(`\bwa_[a-z_]+`).FindAllString(string(guide), -1) {
		if !tools[name] {
			t.Errorf("docs/agents.md names %s, which is not a tool", name)
		}
	}
	warnings := map[string]bool{"NEVER_CONTACTED": true, "QUIET_HOURS": true, "GROUP_CHAT": true, "LARGE_TEXT": true}
	for _, m := range regexp.MustCompile("`([A-Z]{4,}(?:_[A-Z]+)*)`").FindAllStringSubmatch(string(guide), -1) {
		if codes[m[1]] == "" && mediaActions[m[1]] == "" && !warnings[m[1]] {
			t.Errorf("docs/agents.md names %s, which does not exist in the code", m[1])
		}
	}
}

func TestActionReachesTheAgent(t *testing.T) {
	daemon := newFakeDaemon(t)
	cs := connect(t, newServer(Options{BaseURL: daemon.URL, Token: "tok"}))
	cases := []struct{ body, want string }{
		{`{"error":{"code":"RATE_LIMITED","message":"m","detail":{"scope":"chat","retryAfterMs":5}}}`, rateLimitActions["chat"]},
		{`{"error":{"code":"RATE_LIMITED","message":"m","detail":{"scope":"new_scope"}}}`, defaultAction},
		{`{"error":{"code":"BLOCKED","message":"m"}}`, errorActions["BLOCKED"]},
		{`{"error":{"code":"FROM_A_NEWER_DAEMON","message":"m"}}`, defaultAction},
	}
	for _, tc := range cases {
		daemon.setRespond(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, tc.body)
		})
		text, isErr := callTool(t, cs, "wa_send_text", map[string]any{"confirm_token": "ct"})
		if !isErr || !strings.Contains(text, tc.want) {
			t.Errorf("%s: got (%v) %s", tc.body, isErr, text)
		}
	}

	daemon.setRespond(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"path":"/x","error":"WHISPER_FAILED: exit 1"}`)
	})
	text, isErr := callTool(t, cs, "wa_media", map[string]any{"message_id": "M"})
	if isErr || !strings.Contains(text, `"errorAction": "`+mediaActions["WHISPER_FAILED"]) {
		t.Errorf("wa_media: got (%v) %s", isErr, text)
	}
	daemon.setRespond(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"path":"/x","error":null}`)
	})
	if text, _ = callTool(t, cs, "wa_media", map[string]any{"message_id": "M"}); strings.Contains(text, "errorAction") {
		t.Errorf("wa_media without error got an action: %s", text)
	}
}
