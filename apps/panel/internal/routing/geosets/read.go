// Package geosets holds the geo sets: the v2fly files rules name. Here the read that
// is Routing's alone, the tags of a set; the sets with where they stand on the nodes
// read Topology and Provisioning above and live in views. The writes come with
// slice 3.
package geosets

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/names"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
)

// Tags is a page of a set's tags.
type Tags struct {
	Version string           `json:"version"`
	Total   int              `json:"total"`
	Tags    []map[string]any `json:"tags"`
}

// Codes of the refusals.
const (
	CodeNotFound    = "NOT_FOUND"
	CodeNotVerified = "GEO_SET_NOT_VERIFIED"
)

type sets interface {
	Get(ctx context.Context, id uuid.UUID) (routing.GeoSet, bool, error)
}

// Reader answers the reads.
type Reader struct{ sets sets }

// New builds the reader.
func New(s sets) *Reader { return &Reader{sets: s} }

// Tags gives the tags of the set's verified version that contain q, those starting
// with it first, then by name (geo-sets.service.ts:229-242).
func (r *Reader) Tags(ctx context.Context, id uuid.UUID, q string, limit int) (Tags, error) {
	s, found, err := r.sets.Get(ctx, id)
	if err != nil {
		return Tags{}, fmt.Errorf("geo set: %w", err)
	}
	if !found {
		return Tags{}, fmt.Errorf("geo set not found: %w", kernel.Refuse(CodeNotFound, fmt.Sprintf("geo set %s not found", id)))
	}
	if s.Current == nil {
		return Tags{}, fmt.Errorf("geo set is not verified: %w", kernel.Refuse(CodeNotVerified, `"`+s.Name+`" has no verified version yet`))
	}
	needle := names.Lower(names.Trim(q))
	var all []map[string]any
	for _, t := range s.Current.Tags {
		if name, _ := t["name"].(string); strings.Contains(name, needle) {
			all = append(all, t)
		}
	}
	slices.SortStableFunc(all, func(a, b map[string]any) int {
		an, _ := a["name"].(string)
		bn, _ := b["name"].(string)
		as, bs := strings.HasPrefix(an, needle), strings.HasPrefix(bn, needle)
		if as != bs {
			if as {
				return -1
			}
			return 1
		}
		return names.Compare(an, bn)
	})
	out := Tags{Version: s.Current.Version, Total: len(all), Tags: all}
	if len(all) > limit {
		out.Tags = all[:limit]
	}
	if out.Tags == nil {
		out.Tags = []map[string]any{}
	}
	return out, nil
}
