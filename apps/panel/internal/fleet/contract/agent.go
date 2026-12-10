package contract

import (
	"context"
	"encoding/json"
)

// UfwPort is a port the node's ufw allows.
type UfwPort struct {
	Port  int    `json:"port"`
	Proto string `json:"proto"`
}

// UfwPorts is what the agent says ufw allows.
type UfwPorts struct {
	Managed bool      `json:"managed"`
	Ports   []UfwPort `json:"ports"`
}

// AgentError is the agent answering with a status that is not a success.
type AgentError struct {
	Status  int
	Message string
}

func (e *AgentError) Error() string { return e.Message }

// Agent is the node's agent, asked over mTLS at the node's address. A call that
// does not reach it returns another error than AgentError.
type Agent interface {
	ConnLog(ctx context.Context, address string) (json.RawMessage, error)
	UfwPorts(ctx context.Context, address string) (UfwPorts, error)
}
