package awgports

import (
	"crypto/sha256"
	"fmt"
)

type Withdrawal struct {
	Publication
	Intent, Leaf [32]byte
	Completed    bool
}

// CleanupScope commits to the exit's installed mapping, including the
// application version (2). The route digest covers the full GRE plan.
func (p Publication) CleanupScope() [32]byte {
	r, b := p.Request, p.Proof
	return sha256.Sum256([]byte(fmt.Sprintf("iceslab-port-v1|%s|2|%s|%s|%d|%s|%s|%s|%d|%d|%d|%s|%s|%d|%s|%d",
		r.ID, r.DeviceID, b.LeaseID, b.LeaseVersion, b.LocalIP, b.PeerIP, r.Transport, r.First, r.Last, r.PeerFirst, b.LinkID, r.AttemptID, r.RouteRevision, p.RouteDigest, b.RouteDeadline.Unix())))
}
