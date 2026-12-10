package contract

import (
	"errors"

	"github.com/google/uuid"
)

var (
	ErrRegionMissing   = errors.New("region not found")
	ErrRegionNameTaken = errors.New("region name already taken")
	ErrRegionCodeTaken = errors.New("region code already taken")
)

// SavedRegion is the response from creating or updating a region.
type SavedRegion struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	Code      string    `json:"code"`
	CreatedAt string    `json:"createdAt"`
	UpdatedAt string    `json:"updatedAt"`
}

// Region is a region and the number of nodes still linked to it.
type Region struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	Code      string    `json:"code"`
	CreatedAt string    `json:"createdAt"`
	UpdatedAt string    `json:"updatedAt"`
	NodeCount int64     `json:"nodeCount"`
}
