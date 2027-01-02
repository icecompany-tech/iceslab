//go:build !linux

package server

import "errors"

func (s *Server) configureGREStartup(GREStartup) error {
	return errors.New("GRE startup requires Linux")
}
