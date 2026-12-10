package geosets

import (
	"github.com/jackc/pgx/v5/pgxpool"

	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
)

// NewDBStore reads the sets through Routing's own contract.
func NewDBStore(pool *pgxpool.Pool) *routing.GeoSets { return routing.NewGeoSets(pool) }
