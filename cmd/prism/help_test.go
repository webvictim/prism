package main

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"strconv"
	"strings"
	"testing"
)

// Subcommands deliberately kept out of the usage text: internal entry
// points, and flag aliases of a command that is already listed.
var undocumentedSubcommands = map[string]bool{
	"__daemon":  true, // internal; mentioned on its own line
	"--version": true, // alias of `prism version`
	"-v":        true,
	"help":      true, // printing the help doesn't need to advertise itself
	"--help":    true,
	"-h":        true,
}

// prism dispatches on os.Args[1], and the usage text is maintained by
// hand, so the two can drift: `prism pi config` shipped for several
// releases without ever appearing in the help. Every case a user is
// meant to type must show up in the usage output.
func TestEverySubcommandIsDocumented(t *testing.T) {
	names := dispatchedSubcommands(t)
	if len(names) == 0 {
		t.Fatal("no subcommand cases found in main.go — has the dispatch switch moved?")
	}

	var buf bytes.Buffer
	writeUsage(&buf)
	help := buf.String()

	for _, name := range names {
		if undocumentedSubcommands[name] {
			continue
		}
		if !strings.Contains(help, "prism "+name) {
			t.Errorf("subcommand %q is dispatched but missing from the usage text", name)
		}
	}
}

// The inverse: a command advertised in the help has to actually exist,
// so a rename can't leave the help pointing at nothing.
func TestUsageOnlyListsRealSubcommands(t *testing.T) {
	dispatched := make(map[string]bool)
	for _, name := range dispatchedSubcommands(t) {
		dispatched[name] = true
	}

	var buf bytes.Buffer
	writeUsage(&buf)

	for _, line := range strings.Split(buf.String(), "\n") {
		// Command entries are indented under "Usage:"; the unindented
		// first line is the banner, where the second field is the
		// version rather than a subcommand.
		if !strings.HasPrefix(line, "  prism ") {
			continue
		}
		name := strings.Fields(line)[1]
		// A global flag in front of the command (beam_override.go) must
		// be one prism actually reads there.
		if strings.HasPrefix(name, "-") {
			if o, _, _ := takeBeamOverride([]string{name}); o == "" {
				t.Errorf("usage text lists %q, which prism doesn't take before a command", name)
			}
			continue
		}
		if !dispatched[name] {
			t.Errorf("usage text lists %q, which no case in main.go dispatches", name)
		}
	}
}

// dispatchedSubcommands returns the case literals of main's dispatch
// switch, read from the source so the test can't go stale.
func dispatchedSubcommands(t *testing.T) []string {
	t.Helper()
	return switchCases(t, "main.go", "main", "os.Args[1]")
}

// switchCases returns the string case literals of the switch on tag in
// function fn of file.
func switchCases(t *testing.T, file, fn, tag string) []string {
	t.Helper()
	parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	var names []string
	for _, d := range parsed.Decls {
		f, ok := d.(*ast.FuncDecl)
		if !ok || f.Name.Name != fn {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			sw, ok := n.(*ast.SwitchStmt)
			if !ok || sw.Tag == nil || types.ExprString(sw.Tag) != tag {
				return true
			}
			for _, stmt := range sw.Body.List {
				for _, expr := range stmt.(*ast.CaseClause).List {
					lit, ok := expr.(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						continue
					}
					name, err := strconv.Unquote(lit.Value)
					if err != nil {
						t.Fatalf("unquote case %s: %v", lit.Value, err)
					}
					names = append(names, name)
				}
			}
			return true
		})
	}
	if len(names) == 0 {
		t.Fatalf("no cases found in %s's switch on %s in %s: has it moved?", fn, tag, file)
	}
	return names
}
