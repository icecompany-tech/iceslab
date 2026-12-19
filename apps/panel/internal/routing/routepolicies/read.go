// Package routepolicies holds the route policies: the extra rule sets a cascade
// entry can apply by the band its user's id carries.
package routepolicies

import (
	"context"
	"fmt"

	"github.com/google/uuid"
)

// Policy is one policy as the admin API gives it.
type Policy struct {
	ID            uuid.UUID `json:"id"`
	Name          string    `json:"name"`
	Ordinal       int32     `json:"ordinal"`
	DirectDomains []string  `json:"directDomains"`
	BlockDomains  []string  `json:"blockDomains"`
}

type reader interface {
	List(ctx context.Context) ([]Policy, error)
}

// Service answers the module's questions.
type Service struct{ store reader }

// New builds the service over its store.
func New(store reader) *Service { return &Service{store: store} }

// List gives every policy by its band.
func (s *Service) List(ctx context.Context) ([]Policy, error) {
	out, err := s.store.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("route policies: %w", err)
	}
	return out, nil
}
