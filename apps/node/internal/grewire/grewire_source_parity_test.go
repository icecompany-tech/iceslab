package grewire

import (
	"bytes"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
)

type sourceGREField struct {
	name string
	json string
}

// TestGREWireMatchesMonorepoSource compares the generated standalone mirror
// with the real contract files without importing the parent Go module. This is
// what keeps the check usable with GOWORK=off and a Docker context containing
// only apps/node.
func TestGREWireMatchesMonorepoSource(t *testing.T) {
	_, here, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate parity test")
	}
	root := monorepoRootOrSkip(t, here)
	sources := []string{
		filepath.Join(root, "packages", "contract", "contract.go"),
		filepath.Join(root, "packages", "contract", "gre.go"),
		filepath.Join(root, "packages", "contract", "gre_proof.go"),
	}
	types, constants := parseGREContract(t, sources)

	wantTypes := map[string]reflect.Type{
		"ChainGRETunnel":      reflect.TypeOf(ChainGRETunnel{}),
		"GREGeneration":       reflect.TypeOf(GREGeneration{}),
		"GREIdentity":         reflect.TypeOf(GREIdentity{}),
		"GRECommand":          reflect.TypeOf(GRECommand{}),
		"GREAdmittedIntent":   reflect.TypeOf(GREAdmittedIntent{}),
		"GREPredecessor":      reflect.TypeOf(GREPredecessor{}),
		"GREACK":              reflect.TypeOf(GREACK{}),
		"GREProofBundle":      reflect.TypeOf(GREProofBundle{}),
		"GREIntentProof":      reflect.TypeOf(GREIntentProof{}),
		"GREPeerProof":        reflect.TypeOf(GREPeerProof{}),
		"GREDrawingProof":     reflect.TypeOf(GREDrawingProof{}),
		"GREDrawingLinkProof": reflect.TypeOf(GREDrawingLinkProof{}),
	}
	if len(types) != len(wantTypes) {
		t.Fatalf("source struct count=%d want=%d: %v", len(types), len(wantTypes), sortedKeys(types))
	}
	for name, sourceFields := range types {
		mirror, ok := wantTypes[name]
		if !ok {
			t.Fatalf("source has unmirrored GRE type %s", name)
		}
		if mirror.NumField() != len(sourceFields) {
			t.Fatalf("%s fields=%d want=%d", name, mirror.NumField(), len(sourceFields))
		}
		for i, source := range sourceFields {
			field := mirror.Field(i)
			if field.Name != source.name || field.Tag.Get("json") != source.json {
				t.Fatalf("%s field %d=%s/%q want %s/%q", name, i, field.Name, field.Tag.Get("json"), source.name, source.json)
			}
		}
	}

	for name, want := range map[string]string{
		"GREControlPath":    `"/gre/control"`,
		"GREGenerationPath": `"/gre/generation"`,
		"GREIntentPath":     `"/gre/intent"`,
		"GREProofPath":      `"/gre/proof"`,
		"GREProofLifetime":  "30*time.Second",
	} {
		got, ok := constants[name]
		if !ok || compactSourceExpr(got) != compactSourceExpr(want) {
			t.Fatalf("source constant %s=%q want %q", name, got, want)
		}
	}
	for name, want := range map[string]string{
		"GREPrepare": "prepare", "GREProbe": "probe", "GREActivate": "activate", "GRERemove": "remove",
		"GREPrepared": "prepared", "GREProbed": "probed", "GREActivated": "activated", "GRERemoved": "removed",
	} {
		got, ok := constants[name]
		if !ok || compactSourceExpr(got) != strconv.Quote(want) {
			t.Fatalf("source phase %s=%q want %q", name, got, strconv.Quote(want))
		}
	}
}

func monorepoRootOrSkip(t *testing.T, here string) string {
	t.Helper()
	nodeModuleRoot := filepath.Dir(here)
	for {
		if pathExists(filepath.Join(nodeModuleRoot, "go.mod")) {
			break
		}
		parent := filepath.Dir(nodeModuleRoot)
		if parent == nodeModuleRoot {
			t.Skip("standalone-only: apps/node module manifest is absent")
			return ""
		}
		nodeModuleRoot = parent
	}
	for dir := filepath.Dir(nodeModuleRoot); ; dir = filepath.Dir(dir) {
		monorepoMarker := pathExists(filepath.Join(dir, ".git")) ||
			pathExists(filepath.Join(dir, "packages", "contract")) ||
			pathExists(filepath.Join(dir, "apps", "panel", "go.mod"))
		if monorepoMarker {
			for _, relative := range []string{
				filepath.Join("apps", "node", "go.mod"),
				filepath.Join("packages", "contract", "go.mod"),
				filepath.Join("packages", "contract", "contract.go"),
				filepath.Join("packages", "contract", "gre.go"),
				filepath.Join("packages", "contract", "gre_proof.go"),
			} {
				if !pathExists(filepath.Join(dir, relative)) {
					t.Fatalf("monorepo GRE contract is incomplete: missing %s", relative)
				}
			}
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
	}
	t.Skip("standalone-only: monorepo root manifests are absent")
	return ""
}

func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func parseGREContract(t *testing.T, paths []string) (map[string][]sourceGREField, map[string]string) {
	t.Helper()
	types := make(map[string][]sourceGREField)
	constants := make(map[string]string)
	for _, path := range paths {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			switch gen.Tok {
			case token.CONST:
				for _, spec := range gen.Specs {
					values := spec.(*ast.ValueSpec)
					if len(values.Values) != 1 {
						continue
					}
					var formatted bytes.Buffer
					err := format.Node(&formatted, fset, values.Values[0])
					if err != nil {
						t.Fatalf("format constant in %s: %v", path, err)
					}
					for _, name := range values.Names {
						constants[name.Name] = formatted.String()
					}
				}
			case token.TYPE:
				for _, spec := range gen.Specs {
					typeSpec := spec.(*ast.TypeSpec)
					if !strings.HasPrefix(typeSpec.Name.Name, "GRE") && typeSpec.Name.Name != "ChainGRETunnel" {
						continue
					}
					structure, ok := typeSpec.Type.(*ast.StructType)
					if !ok {
						continue
					}
					var fields []sourceGREField
					for _, field := range structure.Fields.List {
						jsonTag := ""
						if field.Tag != nil {
							raw, err := strconv.Unquote(field.Tag.Value)
							if err != nil {
								t.Fatalf("unquote struct tag in %s: %v", path, err)
							}
							jsonTag = reflect.StructTag(raw).Get("json")
						}
						if len(field.Names) == 0 {
							fields = append(fields, sourceGREField{name: sourceTypeName(field.Type), json: jsonTag})
							continue
						}
						for _, name := range field.Names {
							fields = append(fields, sourceGREField{name: name.Name, json: jsonTag})
						}
					}
					types[typeSpec.Name.Name] = fields
				}
			}
		}
	}
	return types, constants
}

func sourceTypeName(expr ast.Expr) string {
	if ident, ok := expr.(*ast.Ident); ok {
		return ident.Name
	}
	if star, ok := expr.(*ast.StarExpr); ok {
		return sourceTypeName(star.X)
	}
	return "<anonymous>"
}

func compactSourceExpr(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, " ", ""), "\t", "")
}

func sortedKeys[M ~map[string]V, V any](values M) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
