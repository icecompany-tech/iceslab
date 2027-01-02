// Package devices provides the operator's HWID inventory and device removal.
package devices

import (
	"context"
	"encoding/json"
	"errors"
	"math"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/devices/sqlcgen"
)

type Store struct {
	queries   *sqlcgen.Queries
	systemMax int
}

func NewStore(db sqlcgen.DBTX, systemMax int) *Store {
	return &Store{queries: sqlcgen.New(db), systemMax: systemMax}
}

type device struct {
	ID          uuid.UUID `json:"id"`
	UserID      uuid.UUID `json:"userId"`
	HWID        string    `json:"hwid"`
	Label       *string   `json:"label"`
	FirstSeenAt string    `json:"firstSeenAt"`
	LastSeenAt  string    `json:"lastSeenAt"`
}

type inventoryDevice struct {
	ID          uuid.UUID `json:"id"`
	UserID      uuid.UUID `json:"userId"`
	Username    string    `json:"username"`
	HWID        string    `json:"hwid"`
	Label       *string   `json:"label"`
	Client      *string   `json:"client"`
	FirstSeenAt string    `json:"firstSeenAt"`
	LastSeenAt  string    `json:"lastSeenAt"`
	Used        int32     `json:"used"`
	Cap         *int32    `json:"cap"`
}

type bucket struct {
	Bucket string `json:"bucket"`
	Users  int32  `json:"users"`
}

type inventory struct {
	Rows         []inventoryDevice `json:"rows"`
	Total        int32             `json:"total"`
	Users        int32             `json:"users"`
	AtLimit      int32             `json:"atLimit"`
	Distribution []bucket          `json:"distribution"`
}

type filter struct {
	search        string
	offset, limit int32
	atLimit       bool
}

// Driver errors may include input or device identifiers. The operator API
// returns the same generic error as Fastify for a failed store operation.
var errStore = errors.New("HWID inventory operation failed")

func (s *Store) userDevices(ctx context.Context, id uuid.UUID) ([]device, error) {
	rows, err := s.queries.UserDevices(ctx, id)
	if err != nil {
		return nil, errStore
	}
	devices := make([]device, 0, len(rows))
	for _, r := range rows {
		devices = append(devices, device{r.ID, r.UserID, r.Hwid, r.Label, httpjson.ISO(r.FirstSeenAt), httpjson.ISO(r.LastSeenAt)})
	}
	return devices, nil
}

func (s *Store) remove(ctx context.Context, id uuid.UUID) error {
	n, err := s.queries.DeleteDevice(ctx, id)
	// Prisma's delete raises P2025 for a missing row. The existing HTTP
	// contract maps that exception to INTERNAL_ERROR.
	if err != nil || n != 1 {
		return errStore
	}
	return nil
}

func (s *Store) inventory(ctx context.Context, f filter) (inventory, error) {
	if s.systemMax <= 0 || s.systemMax > math.MaxInt32 {
		return inventory{}, errStore
	}
	result, err := s.queries.DeviceInventory(ctx, sqlcgen.DeviceInventoryParams{
		SystemMax: int32(s.systemMax), AtLimitOnly: f.atLimit, Search: f.search, PageOffset: f.offset, PageLimit: f.limit,
	})
	if err != nil {
		return inventory{}, errStore
	}
	page := inventory{Total: result.Total, Users: result.Users, AtLimit: result.AtLimit}
	if err := json.Unmarshal(result.Devices, &page.Rows); err != nil {
		return inventory{}, errStore
	}
	for i, name := range []string{"1", "2", "3", "4", "5+"} {
		page.Distribution = append(page.Distribution, bucket{Bucket: name, Users: result.Sizes[i]})
	}
	return page, nil
}
