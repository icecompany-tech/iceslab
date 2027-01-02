package coreinstall

import "errors"

var (
	ErrInstallIDConflict = errors.New("core installation request id conflict")
	ErrInstallBusy       = errors.New("core installation busy")
)
