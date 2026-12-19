package geosets

import (
	"context"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/names"
	"slices"
)

// References returns the distinct rules which would be broken by renaming or deleting a set.
func (v *View) References(ctx context.Context, set string) ([]Use, error) {
	u, e := v.collect(ctx)
	if e != nil {
		return nil, e
	}
	out := []Use{}
	seen := map[Use]bool{}
	for _, s := range u.sites {
		if s.ref.Set == set && !seen[s.owner] {
			seen[s.owner] = true
			out = append(out, s.owner)
		}
	}
	slices.SortStableFunc(out, func(a, b Use) int {
		if c := names.Compare(a.Kind, b.Kind); c != 0 {
			return c
		}
		return names.Compare(a.Name, b.Name)
	})
	return out, nil
}
