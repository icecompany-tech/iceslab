package contract

import (
	"context"
	"errors"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/sqlcgen"
	"github.com/jackc/pgx/v5"
)

type pageQueryRecorder struct {
	sqlcgen.DBTX
	args []any
}

func (db *pageQueryRecorder) Query(_ context.Context, _ string, args ...any) (pgx.Rows, error) {
	db.args = args
	return nil, errors.New("recorded page query")
}

func TestNodesStoreBindsPrismaOffset(t *testing.T) {
	db := &pageQueryRecorder{}
	s := store{queries: sqlcgen.New(db)}
	for _, tc := range []struct {
		page  int64
		limit int
		want  int64
	}{
		{4294967297, 1, 0}, {9007199254740991, 100, 4294967096},
	} {
		_, _, _ = s.page(t.Context(), NodeFilter{Page: tc.page, Limit: tc.limit})
		if len(db.args) != 4 || db.args[2] != tc.want || db.args[3] != int32(tc.limit) {
			t.Errorf("wrong node pagination parameters for page %d", tc.page)
		}
	}
}
