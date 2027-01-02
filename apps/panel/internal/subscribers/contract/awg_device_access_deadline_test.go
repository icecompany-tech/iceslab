package contract

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestAWGDeviceAccessDeadlineFailsClosed(t *testing.T) {
	id := uuid.UUID{15: 1}
	if deadline, err := CheckAWGDeviceAccessDeadline(t.Context(), nil, id, id, id, id); deadline != nil || !errors.Is(err, ErrAWGDeviceAccessDenied) {
		t.Fatalf("missing transaction: deadline=%v, err=%v", deadline, err)
	}

	queryErr := errors.New("subscriber query failed")
	tx := &awgDeviceDeadlineQueryFailure{err: queryErr}
	if deadline, err := CheckAWGDeviceAccessDeadline(t.Context(), tx, id, id, id, id); deadline != nil || !errors.Is(err, queryErr) {
		t.Fatalf("failed subscriber read: deadline=%v, err=%v", deadline, err)
	}
	if tx.queries != 1 || !strings.HasPrefix(tx.query, "-- name: LiveUsers ") {
		t.Fatal("deadline check must start with the existing subscriber lookup")
	}
}

type awgDeviceDeadlineQueryFailure struct {
	pgx.Tx
	err     error
	query   string
	queries int
}

func (tx *awgDeviceDeadlineQueryFailure) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	tx.queries++
	tx.query = query
	return nil, tx.err
}
