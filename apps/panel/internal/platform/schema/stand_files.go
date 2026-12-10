package schema

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"strings"
)

// The stand bootstrap is bound to the public schema shipped with this executable.
// Hash each ordered directory name, NUL, and its 32-byte digest of LF-normalized SQL.
// This also catches missing intermediate migration directories on an empty database.
const standPublicDigest = "64b77a4a0a03805ccc83d5f057365acbc1a2828ac08185a49195c0bd5fe47636"

type standMigration struct {
	name          string
	sql           string
	raw, lf, crlf string
}

func (m standMigration) matchesChecksum(sum string) bool {
	if sum == m.raw || sum == m.lf || sum == m.crlf {
		return true
	}
	// One historical Windows checkout combined fourteen LF lines with one CRLF.
	// Prisma recorded those original bytes; Linux checkouts contain only LF.
	return m.name == "20261127100000_profile_revisions" && sum == "d455cbb1d5c8b1b896ded7799058d9bd236385f60be0d850459d770960fdef91"
}

func standPublicFiles(src fs.FS) ([]standMigration, error) {
	entries, err := fs.ReadDir(src, ".")
	if err != nil {
		return nil, fmt.Errorf("open migration directory: %w", err)
	}
	set := sha256.New()
	var out []standMigration
	for _, e := range entries {
		if e.Name() == "migration_lock.toml" && e.Type().IsRegular() {
			continue
		}
		if !e.IsDir() {
			return nil, errors.New("unexpected entry in the public migration directory")
		}
		body, err := fs.ReadFile(src, e.Name()+"/migration.sql")
		if err != nil {
			return nil, fmt.Errorf("read migration %s: %w", e.Name(), err)
		}
		lf := strings.ReplaceAll(string(body), "\r\n", "\n")
		sum := sha256.Sum256([]byte(lf))
		_, _ = set.Write([]byte(e.Name() + "\x00"))
		_, _ = set.Write(sum[:])
		sql := lf
		// These two canonical scripts control their own transaction. The stand
		// includes their changes and the Prisma receipt in the same outer commit.
		if e.Name() == "20261127090000_squad_display_order" || e.Name() == "20261129100000_subscription_template_revisions" {
			var begin, end bool
			sql, begin = strings.CutPrefix(strings.TrimSpace(lf), "BEGIN;\n")
			sql, end = strings.CutSuffix(sql, "\nCOMMIT;")
			if !begin || !end {
				return nil, fmt.Errorf("unexpected transaction wrapper in %s", e.Name())
			}
		}
		crlf := sha256.Sum256([]byte(strings.ReplaceAll(lf, "\n", "\r\n")))
		raw := sha256.Sum256(body)
		out = append(out, standMigration{name: e.Name(), sql: sql, raw: hex.EncodeToString(raw[:]), lf: hex.EncodeToString(sum[:]), crlf: hex.EncodeToString(crlf[:])})
	}
	if hex.EncodeToString(set.Sum(nil)) != standPublicDigest {
		return nil, errors.New("public migration files do not match this Go build")
	}
	return out, nil
}
