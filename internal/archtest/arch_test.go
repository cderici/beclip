// Package archtest checks the import rules between BeClip's packages.
package archtest

import (
	"os/exec"
	"slices"
	"strings"
	"testing"
)

const module = "github.com/cderici/beclip"

type pkg struct {
	imports []string // direct imports
	deps    []string // transitive internal dependencies, as short names like "store"
}

// listPackages runs go list over the module and returns packages keyed by
// their path relative to the module ("internal/store", "cmd/beclip").
func listPackages(t *testing.T) map[string]pkg {
	t.Helper()
	out, err := exec.Command("go", "list", "-f",
		`{{.ImportPath}}|{{join .Imports ","}}|{{join .Deps ","}}`, module+"/...").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	pkgs := map[string]pkg{}
	for line := range strings.Lines(strings.TrimSpace(string(out))) {
		parts := strings.Split(strings.TrimSpace(line), "|")
		var p pkg
		p.imports = splitNonEmpty(parts[1])
		for _, d := range splitNonEmpty(parts[2]) {
			if name, ok := strings.CutPrefix(d, module+"/internal/"); ok {
				p.deps = append(p.deps, name)
			}
		}
		pkgs[strings.TrimPrefix(parts[0], module+"/")] = p
	}
	return pkgs
}

func splitNonEmpty(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

// known lists every package the rules cover. A package missing from this
// list fails the test, so each new package gets a deliberate rule.
var known = []string{
	"cmd/beclip",
	"deploy",
	"internal/archtest",
	"internal/admin",
	"internal/auth",
	"internal/clock",
	"internal/config",
	"internal/events",
	"internal/items",
	"internal/seal",
	"internal/server",
	"internal/store",
	"web",
}

// forbiddenInCore are import path roots the core packages must not use:
// HTTP, SQL, and the SQLite driver.
var forbiddenInCore = []string{"net/http", "database/sql", "modernc.org/sqlite"}

func hasRoot(path, root string) bool {
	return path == root || strings.HasPrefix(path, root+"/")
}

// rules checks pkgs against the rules of the design and returns violations.
// A rule about a known package that doesn't exist yet is skipped.
func rules(pkgs map[string]pkg) []string {
	var bad []string
	core := []string{"items", "auth", "events"}

	for path := range pkgs {
		if !slices.Contains(known, path) {
			bad = append(bad, "unknown package "+path)
		}
	}

	for _, name := range core {
		p, ok := pkgs["internal/"+name]
		if !ok {
			continue
		}
		for _, imp := range p.imports {
			for _, root := range forbiddenInCore {
				if hasRoot(imp, root) {
					bad = append(bad, name+" imports "+imp)
				}
			}
		}
		for _, other := range []string{"store", "seal", "server", "admin", "items", "auth", "events"} {
			if other != name && slices.Contains(p.deps, other) {
				bad = append(bad, name+" depends on "+other)
			}
		}
	}

	for _, leaf := range []string{"internal/seal", "internal/clock", "internal/config", "web"} {
		if p, ok := pkgs[leaf]; ok && len(p.deps) > 0 {
			bad = append(bad, strings.TrimPrefix(leaf, "internal/")+" depends on "+strings.Join(p.deps, ", "))
		}
	}

	if p, ok := pkgs["internal/store"]; ok {
		for _, d := range p.deps {
			if !slices.Contains([]string{"items", "auth", "clock"}, d) {
				bad = append(bad, "store depends on "+d)
			}
		}
	}

	// The HTTP and CLI layers reach the database and the keys only through
	// the core packages.
	for _, adapter := range []string{"server", "admin"} {
		if p, ok := pkgs["internal/"+adapter]; ok {
			for _, d := range p.deps {
				if d == "store" || d == "seal" {
					bad = append(bad, adapter+" depends on "+d)
				}
			}
		}
	}

	for path, p := range pkgs {
		if path == "cmd/beclip" {
			continue
		}
		for _, adapter := range []string{"server", "admin"} {
			if path != "internal/"+adapter && slices.Contains(p.deps, adapter) {
				bad = append(bad, path+" depends on "+adapter)
			}
		}
	}
	slices.Sort(bad)
	return bad
}

func TestImportRules(t *testing.T) {
	pkgs := listPackages(t)
	if _, ok := pkgs["cmd/beclip"]; !ok {
		t.Fatalf("go list did not report cmd/beclip; got %v", pkgs)
	}
	if bad := rules(pkgs); len(bad) > 0 {
		t.Fatalf("import rule violations:\n%s", strings.Join(bad, "\n"))
	}
}

// TestRulesCatchViolations feeds rules a hand-made package graph that
// breaks every rule once, so a rule that silently stops working fails here.
func TestRulesCatchViolations(t *testing.T) {
	pkgs := map[string]pkg{
		"internal/items":  {imports: []string{"net/http", "net/http/httputil"}, deps: []string{"store"}},
		"internal/auth":   {imports: []string{"database/sql/driver", "modernc.org/sqlite"}, deps: []string{"events"}},
		"internal/event":  {},
		"internal/events": {deps: []string{"seal"}},
		"internal/seal":   {deps: []string{"clock"}},
		"internal/clock":  {},
		"internal/config": {deps: []string{"clock"}},
		"internal/store":  {deps: []string{"items", "seal"}},
		"internal/admin":  {deps: []string{"server", "seal"}},
		"internal/server": {deps: []string{"store"}},
		"cmd/beclip":      {deps: []string{"server", "admin"}},
	}
	want := []string{
		"admin depends on seal",
		"auth depends on events",
		"auth imports database/sql/driver",
		"auth imports modernc.org/sqlite",
		"config depends on clock",
		"events depends on seal",
		"internal/admin depends on server",
		"items depends on store",
		"items imports net/http",
		"items imports net/http/httputil",
		"seal depends on clock",
		"server depends on store",
		"store depends on seal",
		"unknown package internal/event",
	}
	if got := rules(pkgs); !slices.Equal(got, want) {
		t.Fatalf("violations:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got := rules(map[string]pkg{"cmd/beclip": {}}); len(got) != 0 {
		t.Fatalf("missing packages must be skipped, got %v", got)
	}
}
