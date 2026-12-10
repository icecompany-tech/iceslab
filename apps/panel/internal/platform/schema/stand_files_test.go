package schema

import (
	"bytes"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

func TestStandBundleMatchesCommittedPublicMigrations(t *testing.T) {
	root := os.DirFS("../../../../panel-backend/prisma/migrations")
	files, err := standPublicFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 114 {
		t.Fatalf("expected 114 public migrations, got %d", len(files))
	}
	windows := fstest.MapFS{}
	for _, migration := range files {
		path := migration.name + "/migration.sql"
		raw, err := fs.ReadFile(root, path)
		if err != nil {
			t.Fatal(err)
		}
		crlf := bytes.ReplaceAll(bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n")), []byte("\n"), []byte("\r\n"))
		windows[path] = &fstest.MapFile{Data: crlf}
		if strings.HasPrefix(migration.sql, "BEGIN;") || strings.HasSuffix(strings.TrimSpace(migration.sql), "COMMIT;") {
			t.Fatalf("application transaction can escape in %s", migration.name)
		}
	}
	other, err := standPublicFiles(windows)
	if err != nil {
		t.Fatal(err)
	}
	for i := range files {
		if files[i].sql != other[i].sql || files[i].lf != other[i].lf || files[i].crlf != other[i].raw {
			t.Fatalf("line ending changed migration %s", files[i].name)
		}
	}
	for _, m := range other {
		if m.name == "20261127100000_profile_revisions" && !m.matchesChecksum("d455cbb1d5c8b1b896ded7799058d9bd236385f60be0d850459d770960fdef91") {
			t.Fatal("recorded mixed-ending Prisma checksum lost after LF/CRLF checkout")
		}
	}
	first := files[0].name + "/migration.sql"
	windows[first] = &fstest.MapFile{Data: []byte("SELECT 1;")}
	if _, err := standPublicFiles(windows); err == nil {
		t.Fatal("modified DDL accepted")
	}
	delete(windows, first)
	if _, err := standPublicFiles(windows); err == nil {
		t.Fatal("incomplete migration set accepted")
	}
}
