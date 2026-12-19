package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestRepoHasNoExternalDependencies enforces AGENTS.md Principle C: xscrub
// depends only on the Go standard library. If a third-party dependency is ever
// added deliberately, update both this test and .golangci.yml's depguard list.
func TestRepoHasNoExternalDependencies(t *testing.T) {
	b, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		switch fields[0] {
		case "require", "replace", "retract", "exclude":
			t.Errorf("go.mod contains %q directive; xscrub must remain stdlib-only unless explicitly approved", fields[0])
		}
	}
}

// TestEveryPackageHasTestsAndDocsInAgentsMD enforces AGENTS.md Section 3 and
// Section 6: every Go package has at least one *_test.go file and is recorded
// in AGENTS.md's Repository Layout table, and every Fuzz* target listed in
// AGENTS.md exists in its package.
func TestEveryPackageHasTestsAndDocsInAgentsMD(t *testing.T) {
	agentsBytes, err := os.ReadFile("AGENTS.md")
	if err != nil {
		t.Fatal(err)
	}
	agents := string(agentsBytes)

	pkgFiles := map[string][]string{}
	pkgTests := map[string][]string{}
	err = filepath.WalkDir(".", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if p != "." && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") {
			return nil
		}
		dir := filepath.ToSlash(filepath.Dir(p))
		if strings.HasSuffix(p, "_test.go") {
			pkgTests[dir] = append(pkgTests[dir], p)
		} else {
			pkgFiles[dir] = append(pkgFiles[dir], p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	for dir := range pkgFiles {
		if len(pkgTests[dir]) == 0 {
			t.Errorf("package %q has no *_test.go files (AGENTS.md Section 6)", dir)
		}
		tableCell := "`" + dir + "`"
		if !strings.Contains(agents, tableCell) {
			t.Errorf("package %q is missing from AGENTS.md Repository Layout table (AGENTS.md Section 3)", dir)
		}
	}

	// Verify every Fuzz* target documented in AGENTS.md exists in the package named on that row.
	rowRE := regexp.MustCompile(`(?m)^\| ` + "`" + `([^` + "`" + `]+)` + "`" + `.*$`)
	fuzzRE := regexp.MustCompile("`(Fuzz[A-Za-z0-9_]+)`")
	for _, m := range rowRE.FindAllStringSubmatch(agents, -1) {
		row, dir := m[0], m[1]
		wantFuzz := fuzzRE.FindAllStringSubmatch(row, -1)
		if len(wantFuzz) == 0 {
			continue
		}
		found := fuzzTargetsInDir(t, pkgTests[dir])
		for _, fm := range wantFuzz {
			if !slices.Contains(found, fm[1]) {
				t.Errorf("AGENTS.md lists fuzz target %s for %q, but no such Fuzz* function exists (found: %v)",
					fm[1], dir, found)
			}
		}
	}
}

func fuzzTargetsInDir(t *testing.T, testFiles []string) []string {
	t.Helper()
	fset := token.NewFileSet()
	var targets []string
	for _, p := range testFiles {
		file, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", p, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Fuzz") {
				targets = append(targets, fn.Name.Name)
			}
		}
	}
	return targets
}

// TestGitignoreProtectsPersonalDataAndSecrets ensures .gitignore keeps
// excluding local X archives, progress files, cookies, and OAuth tokens.
func TestGitignoreProtectsPersonalDataAndSecrets(t *testing.T) {
	b, err := os.ReadFile(".gitignore")
	if err != nil {
		t.Fatal(err)
	}
	lines := map[string]bool{}
	for line := range strings.SplitSeq(string(b), "\n") {
		lines[strings.TrimSpace(line)] = true
	}
	for _, pattern := range []string{
		"*.zip",
		"*.jsonl",
		".env",
		".env.*",
		".envrc",
		"cookies*.json",
		"x-oauth2-token.json",
		".archives/",
	} {
		if !lines[pattern] {
			t.Errorf(".gitignore missing required personal-data/credential pattern %q", pattern)
		}
	}
}

// TestWorkflowActionsAreSHAPinned enforces AGENTS.md Section 8: every GitHub
// Action in .github/workflows/ must be pinned to a full 40-hex-character commit
// SHA with a trailing version comment, and workflows must declare minimal
// top-level permissions.
func TestWorkflowActionsAreSHAPinned(t *testing.T) {
	workflows, err := filepath.Glob(filepath.Join(".github", "workflows", "*.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(workflows) == 0 {
		t.Fatal("no workflow files found under .github/workflows/")
	}

	usesRE := regexp.MustCompile(`^\s*(?:-\s*)?uses:\s*(\S+)(.*)$`)
	shaPinRE := regexp.MustCompile(`^[^@]+@[0-9a-f]{40}$`)
	versionCommentRE := regexp.MustCompile(`#\s*v[0-9]`)

	for _, wf := range workflows {
		b, err := os.ReadFile(wf)
		if err != nil {
			t.Fatal(err)
		}
		text := string(b)
		if !strings.Contains(text, "permissions:\n  contents: read") {
			t.Errorf("%s: missing top-level 'permissions: contents: read'", wf)
		}
		for i, line := range strings.Split(text, "\n") {
			m := usesRE.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			ref, rest := m[1], m[2]
			if strings.HasPrefix(ref, "./") {
				continue
			}
			if !shaPinRE.MatchString(ref) {
				t.Errorf("%s:%d: action %q is not pinned to a 40-hex commit SHA", wf, i+1, ref)
			}
			if !versionCommentRE.MatchString(rest) {
				t.Errorf("%s:%d: action %q is missing a trailing version comment (e.g. '# v1')", wf, i+1, ref)
			}
		}
	}
}
