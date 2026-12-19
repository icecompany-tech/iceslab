package internal_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every aggregate file, internal/<context>/<module>/<module>.go, is named in both
// lists of .golangci.yml that keep it pure (codex, rule 17): depguard's aggregate
// rule and forbidigo's exclusion. A glob cannot say "the file named as its
// directory", so the lists are written by hand and this keeps them whole.
func TestEveryAggregateIsLinted(t *testing.T) {
	raw, err := os.ReadFile("../.golangci.yml")
	if err != nil {
		t.Fatal(err)
	}
	config := string(raw)
	found := 0
	err = filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		parts := strings.Split(filepath.ToSlash(path), "/")
		// A context's contract is its door, not a module: contract/contract.go holds
		// read models, which carry no rules to keep pure.
		if len(parts) != 3 || !isContext(parts[0]) || parts[1] == "contract" || parts[2] != parts[1]+".go" {
			return nil
		}
		found++
		rel := "internal/" + filepath.ToSlash(path)
		if !strings.Contains(config, `"**/`+rel+`"`) {
			t.Errorf("%s is not in depguard's aggregate rule", rel)
		}
		if !strings.Contains(config, strings.ReplaceAll(rel, ".", `\.`)) {
			t.Errorf("%s is not in forbidigo's path-except", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if found == 0 {
		t.Fatal("no aggregate file found: the walk is in the wrong place")
	}
}

func isContext(dir string) bool {
	_, ok := levels()[dir]
	return ok
}
