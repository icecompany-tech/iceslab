package profiles

import (
	"github.com/jackc/pgx/v5/pgxpool"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
)

// NewDBStore reads the profiles through Catalog's own contract.
func NewDBStore(pool *pgxpool.Pool) *catalog.Profiles { return catalog.NewProfiles(pool) }
