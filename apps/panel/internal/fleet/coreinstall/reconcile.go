// Package coreinstall contains the side-effect-free state machine used by the
// core-installation scheduler. Keeping the transition rules here makes retries
// safe and lets the database/transport adapter apply one validated patch.
package coreinstall

import "time"

const (
	Queued      = "queued"
	Running     = "running"
	Succeeded   = "succeeded"
	Failed      = "failed"
	Interrupted = "interrupted"
)

// Operation is the persisted subset needed to reconcile an installation.
type Operation struct {
	ID, Engine, Status, Code string
	Accepted                 bool
	ExpiresAt                time.Time
	ExpectedVersion          string
	ExpectedToolsVersion     string
}

// Node is the scheduler's current node state.
type Node struct{ Disabled bool }

// Observation is the bounded response from the node. Missing is true only for
// a confirmed INSTALL_NOT_FOUND response, not for a transport failure.
type Observation struct {
	Missing                                         bool
	MissingCode                                     string
	ID, Engine, Status, Version, ToolsVersion, Code string
}

// Patch is applied atomically with a compare-and-set on the original status and
// accepted flag. A nil Patch means that no persisted change is required.
type Patch struct {
	Status       *string
	Accepted     *bool
	Reachable    *bool
	Version      *string
	ToolsVersion *string
	Code         *string
}

func str(v string) *string { return &v }
func boolean(v bool) *bool { return &v }

// Reconcile validates one observation and returns the exact state patch. It
// deliberately keeps active rows active on ambiguous transport failures: an
// HTTP timeout cannot prove that the agent did not accept the ticket.
func Reconcile(op Operation, node Node, obs Observation, dispatch bool, now time.Time) *Patch {
	if op.Status != Queued && op.Status != Running {
		return nil
	}
	if obs.MissingCode == "transport" {
		return patchReachableCode(false, "NODE_UNREACHABLE")
	}
	if obs.Missing {
		if obs.MissingCode != "INSTALL_NOT_FOUND" {
			return patchReachableCode(true, "INSTALLER_UNAVAILABLE")
		}
		if op.Accepted {
			return terminalPatch(Interrupted, true, "INSTALL_STATUS_LOST")
		}
		if !now.Before(op.ExpiresAt) {
			return terminalPatch(Failed, true, "INSTALL_TICKET_EXPIRED")
		}
		if node.Disabled {
			return terminalPatch(Failed, true, "NODE_DISABLED")
		}
		if !dispatch {
			return patchReachableCode(true, "")
		}
		// Dispatch is performed by the adapter. No observation is a valid result
		// until the agent responds; leave the row queued/running.
		return nil
	}
	if obs.ID != op.ID || obs.Engine != op.Engine || obs.Status == "" {
		return patchReachableCode(true, "INSTALL_STATUS_UNKNOWN")
	}
	if op.Status == Running && obs.Status == Queued {
		return nil
	}
	if obs.Status == Succeeded {
		if trimVersion(obs.Version) != trimVersion(op.ExpectedVersion) ||
			(op.ExpectedToolsVersion != "" && trimVersion(obs.ToolsVersion) != trimVersion(op.ExpectedToolsVersion)) {
			return terminalPatch(Failed, true, "VERSION_NOT_CONFIRMED")
		}
	}
	code := ""
	if obs.Status == Failed || obs.Status == Interrupted {
		code = safeCode(obs.Code)
	}
	p := &Patch{Status: str(obs.Status), Accepted: boolean(true), Reachable: boolean(true), Version: str(obs.Version), ToolsVersion: str(obs.ToolsVersion), Code: str(code)}
	return p
}

func trimVersion(v string) string {
	for len(v) > 0 && v[0] == 'v' {
		v = v[1:]
	}
	return v
}
func safeCode(v string) string {
	switch v {
	case "UNTRUSTED_RELEASE", "NODE_INSTALL_BUSY", "INSTALL_ID_CONFLICT", "INSTALL_TICKET_EXPIRED", "INSTALLER_UNAVAILABLE", "INSTALL_INTERRUPTED", "INSTALL_FAILED", "VERSION_NOT_CONFIRMED", "UNSUPPORTED_ARCH", "INVALID_TICKET", "INVALID_SELECTION", "SOURCE_UNAVAILABLE", "CHECKSUM_MISMATCH", "RECIPE_INVALID":
		return v
	}
	return "INSTALL_FAILED"
}
func patchReachableCode(reachable bool, code string) *Patch {
	return &Patch{Reachable: boolean(reachable), Code: str(code)}
}
func terminalPatch(status string, reachable bool, code string) *Patch {
	return &Patch{Status: str(status), Accepted: boolean(true), Reachable: boolean(reachable), Code: str(code)}
}
