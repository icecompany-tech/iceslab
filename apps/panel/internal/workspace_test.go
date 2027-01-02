package internal_test

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The workspace at the root (go.work) ties apps/panel, apps/node and
// packages/contract. The agent's release builds run inside a checkout, so Go finds
// go.work there too: these hold it to what does not change a shipped binary
// (checked 10.11: the same linux binary with and without it, -buildvcs=false).

func goLine(t *testing.T, path, directive string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^` + directive + `\s+(\S+)\s*$`).FindSubmatch(raw)
	if m == nil {
		t.Fatalf("%s: no %s line", path, directive)
	}
	return string(m[1])
}

// In workspace mode Go takes the toolchain from go.work, not from the module: one
// without the line would build the agent on go.work's go version.
func TestTheWorkspaceRunsTheModulesToolchain(t *testing.T) {
	want := goLine(t, "../../../go.work", "toolchain")
	for _, mod := range []string{"../go.mod", "../../node/go.mod", "../../../packages/contract/go.mod"} {
		if got := goLine(t, mod, "toolchain"); got != want {
			t.Errorf("%s: toolchain %s, go.work %s", mod, got, want)
		}
	}
	raw, err := os.ReadFile("../../../go.work")
	if err != nil {
		t.Fatal(err)
	}
	for _, use := range []string{"./apps/node", "./apps/panel", "./packages/contract"} {
		if !strings.Contains(string(raw), use) {
			t.Errorf("go.work does not use %s", use)
		}
	}
}

// Every shipped NODE build must opt out of the monorepo workspace. Otherwise a
// workspace-only module can silently enter the release binary while the
// Dockerfile and installer build from apps/node alone.
func TestTheAgentReleaseBuildsAreWorkspaceIndependent(t *testing.T) {
	builds := []string{
		"../../../.github/workflows/release.yml",
		"../../node/Dockerfile",
		"../../../scripts/install-iceslab-node.sh",
	}
	buildRE := regexp.MustCompile(`(?m)GOWORK=off[^\n]*\bgo build\b`)
	for _, path := range builds {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !buildRE.Match(raw) {
			t.Errorf("%s: Node build is not explicitly GOWORK=off", path)
		}
	}
	raw, err := os.ReadFile("../../node/go.sum")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^github\.com/google/uuid v1\.6\.0 h1:`).Match(raw) {
		t.Fatal("apps/node/go.sum lacks the pinned uuid checksum")
	}
}

type decl struct {
	kind   string // struct, type or const
	fields []string
}

// decls reads a file's types and constants as text: name, and for a struct each
// field's name, type and tag in order.
func decls(t *testing.T, path string) map[string]decl {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	text := func(n ast.Node) string {
		var b bytes.Buffer
		if err := printer.Fprint(&b, fset, n); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	out := map[string]decl{}
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range g.Specs {
			switch s := spec.(type) {
			case *ast.TypeSpec:
				st, ok := s.Type.(*ast.StructType)
				if !ok {
					out[s.Name.Name] = decl{kind: "type", fields: []string{text(s.Type)}}
					continue
				}
				var fields []string
				for _, fl := range st.Fields.List {
					tag := ""
					if fl.Tag != nil {
						tag = fl.Tag.Value
					}
					for _, n := range fl.Names {
						fields = append(fields, n.Name+" "+text(fl.Type)+" "+tag)
					}
				}
				out[s.Name.Name] = decl{kind: "struct", fields: fields}
			case *ast.ValueSpec:
				if g.Tok != token.CONST {
					continue
				}
				for i, n := range s.Names {
					v := ""
					if i < len(s.Values) {
						v = text(s.Values[i])
					}
					typ := ""
					if s.Type != nil {
						typ = text(s.Type)
					}
					out[n.Name] = decl{kind: "const", fields: []string{typ + " = " + v}}
				}
			}
		}
	}
	return out
}

// Until the agent takes packages/contract (C2, a step of its own with BACK), the
// contract is held to the agent's dto.go: every type and constant of it is there,
// with the same fields, types and json tags in the same order (ARCH 10.11). The
// agent's own guard (BACK, after Bk-170) replaces this one.
func TestTheContractIsTheAgentsDTO(t *testing.T) {
	contract := decls(t, "../../../packages/contract/contract.go")
	dto := decls(t, "../../node/internal/dto/dto.go")
	if len(contract) == 0 {
		t.Fatal("no declarations read from packages/contract")
	}
	for name, c := range contract {
		d, ok := dto[name]
		if !ok {
			t.Errorf("%s: not in dto.go", name)
			continue
		}
		if c.kind != d.kind || !slices.Equal(c.fields, d.fields) {
			t.Errorf("%s differs from dto.go:\n contract %v\n dto      %v", name, c.fields, d.fields)
		}
	}
	t.Logf("contract declarations equal to dto.go: %d", len(contract))
}
