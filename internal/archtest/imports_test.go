// Package archtest checks the import boundaries of docs/architecture.md.
package archtest

import (
	"os/exec"
	"strings"
	"testing"
)

const module = "github.com/kelvynkrug/whats-bridge/"

// leaves import nothing from internal/, directly or not.
var leaves = []string{"internal/apperr", "internal/logx", "internal/waproto"}

// bannedDeps entries are prefixes: banning internal/media also bans internal/media/outbound.
//
// store never reaches whatsapp, so published migrations cannot share constants with live
// code. whatsapp never reaches media: the gate orchestrates the two. The CLI and the MCP
// server talk to the daemon only over HTTP, so they never link the WhatsApp session, the
// send gate or the API, not even indirectly. The CLI reaches the database only through the
// importer, which runs with the daemon stopped.
var (
	bannedDeps = map[string][]string{
		"internal/store":    {"internal/whatsapp"},
		"internal/whatsapp": {"internal/media"},
		"internal/cli":      {"internal/whatsapp", "internal/send", "internal/api", "internal/daemon"},
		"internal/mcp":      {"internal/whatsapp", "internal/send", "internal/api", "internal/daemon", "internal/store", "internal/importer"},
	}
	bannedImports = map[string][]string{
		"internal/cli": {"internal/store"},
	}
)

func goList(t *testing.T, args ...string) []string {
	t.Helper()
	out, err := exec.Command("go", append([]string{"list"}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("go list %v: %v\n%s", args, err, out)
	}
	return strings.Fields(string(out))
}

func matches(pkg, banned string) bool {
	full := module + banned
	return pkg == full || strings.HasPrefix(pkg, full+"/")
}

func check(t *testing.T, pkg string, got, banned []string, kind string) {
	t.Helper()
	for _, p := range got {
		for _, b := range banned {
			if matches(p, b) {
				t.Errorf("%s %s %s", pkg, kind, strings.TrimPrefix(p, module))
			}
		}
	}
}

func TestImportBoundaries(t *testing.T) {
	for pkg, banned := range bannedDeps {
		check(t, pkg, goList(t, "-deps", module+pkg), banned, "depends on")
	}
	for pkg, banned := range bannedImports {
		check(t, pkg, goList(t, "-f", `{{join .Imports " "}}`, module+pkg), banned, "imports")
	}
}

func TestLeafPackages(t *testing.T) {
	for _, pkg := range leaves {
		for _, dep := range goList(t, "-deps", module+pkg) {
			if dep != module+pkg && matches(dep, "internal") {
				t.Errorf("%s is a leaf but depends on %s", pkg, strings.TrimPrefix(dep, module))
			}
		}
	}
}

func TestMatches(t *testing.T) {
	if !matches(module+"internal/media/outbound", "internal/media") {
		t.Error("subpackage not matched")
	}
	if matches(module+"internal/mediax", "internal/media") {
		t.Error("sibling with a shared prefix matched")
	}
}
