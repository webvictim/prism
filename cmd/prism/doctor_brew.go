package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// The tap's two formulas. They install the same `prism` and conflict, so
// only one is linked; the other is built and upgraded but never run.
const (
	brewStable = "prism"
	brewRC     = "prism-rc"
)

// brewInstall is the Homebrew formula a prism binary belongs to, and the
// versions of the other formula installed beside it.
type brewInstall struct {
	Formula string   // brewStable or brewRC
	Version string   // the Cellar directory this binary is in
	Other   string   // the other formula
	OtherAt []string // its installed versions; empty when it isn't installed
}

// brewInstallOf reads exe's place in a Homebrew Cellar
// (<prefix>/Cellar/<formula>/<version>/bin/prism). ok is false for a
// binary brew didn't install, such as a `make install` one.
func brewInstallOf(exe string) (b brewInstall, ok bool) {
	bin := filepath.Dir(exe)
	verDir := filepath.Dir(bin)
	formulaDir := filepath.Dir(verDir)
	cellar := filepath.Dir(formulaDir)
	if filepath.Base(bin) != "bin" || filepath.Base(cellar) != "Cellar" {
		return brewInstall{}, false
	}
	b.Formula, b.Version = filepath.Base(formulaDir), filepath.Base(verDir)
	switch b.Formula {
	case brewStable:
		b.Other = brewRC
	case brewRC:
		b.Other = brewStable
	default:
		return brewInstall{}, false
	}
	entries, _ := os.ReadDir(filepath.Join(cellar, b.Other))
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			b.OtherAt = append(b.OtherAt, e.Name())
		}
	}
	sort.Strings(b.OtherAt)
	return b, true
}

// checkBrewFormulas warns when both formulas are installed: the one not
// linked is still upgraded, so `brew upgrade` seems to bring a release
// that this machine never runs.
func checkBrewFormulas(r *report, exe string) {
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	b, ok := brewInstallOf(exe)
	if !ok || len(b.OtherAt) == 0 {
		return
	}
	detail := fmt.Sprintf("both formulas are installed: this is %s %s, and %s %s is installed but not run",
		b.Formula, b.Version, b.Other, strings.Join(b.OtherAt, ", "))
	fix := "keep this one: `brew uninstall " + b.Other + "`"
	if b.Formula == brewRC {
		fix += " (prism-rc gets every release); or go back to stable: `brew uninstall prism-rc && brew link prism && prism down && prism up`"
	}
	r.warn("homebrew", detail, fix)
}
