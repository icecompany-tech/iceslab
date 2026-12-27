package contract

import (
	"errors"
)

var (
	ErrAgentPersonalSourceUnsupported = errors.New("node does not support personal source reconciliation")
	ErrAgentPersonalSourceStale       = errors.New("personal source revision is stale")
)
