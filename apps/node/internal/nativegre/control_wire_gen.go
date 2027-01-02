// Code generated from packages/contract/native_gre_control.go. DO NOT EDIT.

package nativegre

import (
	"time"

	"github.com/google/uuid"
)

type NativeGRESide string

const (
	NativeGREEntry NativeGRESide = "entry"
	NativeGREExit  NativeGRESide = "exit"
)

// NativeGREFence names one endpoint's effects. ValidUntil is the original
// traffic deadline even on a later revoke. The authenticated agent must fence
// a revoked revision across restarts and accept a repeat with no effects.
type NativeGREFence struct {
	Side       NativeGRESide `json:"side"`
	LinkID     uuid.UUID     `json:"linkId"`
	AttemptID  uuid.UUID     `json:"attemptId"`
	NodeID     uuid.UUID     `json:"nodeId"`
	Generation uuid.UUID     `json:"generation"`
	Revision   string        `json:"revision"`
	PlanSHA256 string        `json:"planSha256"`
	ValidUntil time.Time     `json:"validUntil"`
}

type NativeGREPrepareRequest struct {
	Fence NativeGREFence `json:"fence"`
	Plan  NativeGREPlan  `json:"plan"`
}

type NativeGRECommitRequest struct {
	Fence         NativeGREFence  `json:"fence"`
	EntryProbe    NativeGREACK    `json:"entryProbe"`
	ExitProbe     NativeGREACK    `json:"exitProbe"`
	ExitCommitted *NativeGREFence `json:"exitCommitted,omitempty"`
}
