//go:build !linux

package server

import (
	"context"
	"errors"
)

func DetectGREStartup(_ context.Context, stateDir, _ string) (*GREStartup, error) {
	if stateDir == "" {
		return nil, nil
	}
	return nil, errors.New("GRE startup requires Linux")
}
