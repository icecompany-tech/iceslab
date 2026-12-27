// Package internal_test holds the layout's rules (codex, rule 13, and S): which
// package may import which, by the level map of docs/arch/spec/03-domain.md,
// section 3, and which package names do not exist.
package internal_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const modulePath = "github.com/icecompany-tech/iceslab/apps/panel"

// levels is the map of contexts, 03-domain.md, section 3. A context sees only the
// contract of a context below it; kernel and platform are level 0 and see no
// context; app sees everything.
func levels() map[string]int {
	return map[string]int{
		"journal":      1,
		"access":       2,
		"fleet":        2,
		"routing":      3,
		"metering":     3,
		"catalog":      4,
		"topology":     5,
		"subscribers":  6,
		"provisioning": 7,
		"delivery":     7,
		"views":        8,
		"alerts":       9,
	}
}

// edgeDirs are the level 0 parts under internal/ that are not contexts.
func edgeDirs() []string { return []string{"kernel", "platform"} }

// where says what a package path is: "cmd", "app", "kernel", "platform", a context
// name, or "" outside this module's internal tree.
func where(pkg string) (kind, rest string) {
	p := strings.TrimPrefix(pkg, modulePath+"/")
	if p == pkg {
		return "", ""
	}
	if strings.HasPrefix(p, "cmd/") {
		return "cmd", ""
	}
	if p == "parity" || strings.HasPrefix(p, "features") {
		return "tests", ""
	}
	parts := strings.SplitN(strings.TrimPrefix(p, "internal/"), "/", 2)
	if len(parts) == 2 {
		rest = parts[1]
	}
	return parts[0], rest
}

// breaks returns why from may not import to, or "".
func breaks(from, to string) string {
	toKind, toRest := where(to)
	if toKind == "" || from == to {
		return "" // the standard library, a dependency, or a test through its package's door
	}
	fromKind, _ := where(from)
	// The public owner client reuses only transport and offline profile
	// validation/rendering. It has no access to application wiring or stores.
	const client = modulePath + "/awgowner"
	if from == client {
		switch to {
		case modulePath + "/internal/platform/mtls", modulePath + "/internal/platform/awgprofile", modulePath + "/internal/delivery/render":
			return ""
		default:
			return "owner client may only import mTLS and local AWG profile code"
		}
	}
	if to == client && fromKind != "tests" {
		return "the owner client is external to the panel runtime"
	}
	lv := levels()
	switch {
	case toKind == "cmd":
		return "nothing imports a command"
	case toKind == "tests":
		if fromKind != "tests" {
			return "nothing imports the scenario or parity tests"
		}
		return ""
	case toKind == "app":
		if fromKind != "cmd" && fromKind != "tests" {
			return "only a command imports app"
		}
		return ""
	case fromKind == "app" || fromKind == "cmd" || fromKind == "tests":
		return "" // the composition sees everything
	}
	_, toIsContext := lv[toKind]
	_, fromIsContext := lv[fromKind]
	if !toIsContext && !isEdge(toKind) {
		return "internal/" + toKind + " is not in the level map"
	}
	if !fromIsContext && !isEdge(fromKind) {
		return "internal/" + fromKind + " is not in the level map"
	}
	switch {
	case fromKind == "kernel" && toKind != "kernel":
		return "the kernel imports nothing of the panel"
	case isEdge(fromKind) && toIsContext:
		return "kernel and platform see no context"
	case !toIsContext:
		return "" // a context may use kernel and platform
	case fromKind == toKind:
		return "" // inside one context
	case lv[toKind] >= lv[fromKind]:
		if lv[toKind] == lv[fromKind] {
			return "contexts of one level do not see each other"
		}
		return "a context sees only contexts below it"
	case toRest != "contract" && !strings.HasPrefix(toRest, "contract/"):
		return "another context only through its contract"
	}
	return ""
}

func isEdge(kind string) bool {
	for _, e := range edgeDirs() {
		if kind == e {
			return true
		}
	}
	return false
}

func TestTheRulesThemselves(t *testing.T) {
	const m = modulePath + "/internal/"
	for _, c := range []struct {
		name, from, to string
		bad            bool
	}{
		{"upwards", m + "fleet/nodes", m + "catalog/contract", true},
		{"a neighbour of the same level", m + "routing/presets", m + "metering/contract", true},
		{"below, but not through the contract", m + "catalog/profiles", m + "routing/geo", true},
		{"below, inside the contract's tree", m + "catalog/profiles", m + "routing/contract/events", false},
		{"below, through the contract", m + "catalog/profiles", m + "fleet/contract", false},
		{"the kernel reaching up", m + "kernel", m + "platform/names", true},
		{"platform reaching a context", m + "platform/gate", m + "access/contract", true},
		{"a context using platform", m + "access/auth", m + "platform/names", false},
		{"a context using the kernel", m + "access/auth", m + "kernel", false},
		{"inside one context", m + "access/auth", m + "access/auth/sqlcgen", false},
		{"inside one context, another module", m + "subscribers/users", m + "subscribers/squads", false},
		{"app sees everything", m + "app", m + "access/auth", false},
		{"a context importing app", m + "access/auth", m + "app", true},
		{"a command", m + "app", modulePath + "/cmd/iceslab", true},
		{"a directory outside the map", m + "access/auth", m + "modules/notify", true},
		{"the standard library", m + "kernel", "time", false},
		{"owner transport", modulePath + "/awgowner", m + "platform/mtls", false},
		{"owner profile", modulePath + "/awgowner", m + "platform/awgprofile", false},
		{"owner export", modulePath + "/awgowner", m + "delivery/render", false},
		{"owner has no access to stores", modulePath + "/awgowner", m + "provisioning/awgdevices", true},
		{"owner cannot start the panel", modulePath + "/awgowner", m + "app", true},
		{"server excludes external client", m + "app", modulePath + "/awgowner", true},
		{"owner parity", modulePath + "/parity", modulePath + "/awgowner", false},
	} {
		if got := breaks(c.from, c.to) != ""; got != c.bad {
			t.Errorf("%s: %s -> %s: broken = %v, want %v", c.name, c.from, c.to, got, c.bad)
		}
	}
}

func TestTheTree(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "util", "utils", "common", "helpers", "misc", "shared", "modules":
				t.Errorf("%s: a package is named for what it gives (codex, S); modules gave way to contexts", path)
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		rel, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		pkg := modulePath + "/" + filepath.ToSlash(rel)
		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range file.Imports {
			to, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				return err
			}
			if why := breaks(pkg, to); why != "" {
				t.Errorf("%s imports %s: %s", filepath.ToSlash(rel)+"/"+filepath.Base(path), to, why)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "cmd", "iceslab", "main.go")); err != nil {
		t.Fatal("the walk did not start at the module's root")
	}
}

// Every directory right under internal/ is in the map, so a new one cannot slip in
// without a level.
func TestEveryTopDirectoryHasALevel(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.IsDir() || e.Name() == "app" || e.Name() == "testdata" {
			continue
		}
		if _, ok := levels()[e.Name()]; !ok && !isEdge(e.Name()) {
			t.Errorf("internal/%s has no level in 03-domain.md, section 3", e.Name())
		}
	}
}
