// Package namedoutbounds holds the foreign ways out a cascade direction can stand on.
// Who stands on one is Topology's to say: the answer of the admin API puts the two
// together in internal/views.
package namedoutbounds

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

// Outbound is one stored outbound. Config goes whole, its shape is the type's.
type Outbound struct {
	ID          uuid.UUID
	Name        string
	Type        string
	CountryCode *string
	Config      any
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// ConfigForReader applies the same credential projection to reads and writes.
func ConfigForReader(value any, restricted bool) any {
	if value == nil {
		return map[string]any{}
	}
	if !restricted {
		return value
	}
	switch c := value.(type) {
	case map[string]any:
		if _, has := c["password"]; has {
			visible := maps.Clone(c)
			delete(visible, "password")
			return visible
		}
	case []any:
		visible := make(map[string]any, len(c))
		for i, item := range c {
			visible[strconv.Itoa(i)] = item
		}
		return visible
	}
	return value
}

// CodeNotFound is the refusal of an id of nothing.
const CodeNotFound = "NOT_FOUND"

// errNoRow is the store's word for an id of nothing.
var errNoRow = errors.New("no such named outbound")

type reader interface {
	List(ctx context.Context) ([]Outbound, error)
	ByID(ctx context.Context, id uuid.UUID) (Outbound, error)
}

// Service answers the module's questions.
type Service struct{ store reader }

// New builds the service over its store.
func New(store reader) *Service { return &Service{store: store} }

// List gives every outbound by name.
func (s *Service) List(ctx context.Context) ([]Outbound, error) {
	out, err := s.store.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("named outbounds: %w", err)
	}
	return out, nil
}

// Get gives one outbound, or the refusal NOT_FOUND in the old words.
func (s *Service) Get(ctx context.Context, id uuid.UUID) (Outbound, error) {
	out, err := s.store.ByID(ctx, id)
	if errors.Is(err, errNoRow) {
		return Outbound{}, fmt.Errorf("named outbound not found: %w", kernel.Refuse(CodeNotFound, fmt.Sprintf("Named outbound %s not found", id)))
	}
	if err != nil {
		return Outbound{}, fmt.Errorf("named outbound: %w", err)
	}
	return out, nil
}
