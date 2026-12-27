package exitrights

import (
	"github.com/google/uuid"
	"net/netip"
)

// Require one explicit, independently verifiable personal grant per
// protocol. Catalog selection and address discovery happen before the sale.
func validatePairRequests(xray, awg LeaseRequest) error {
	if xray.OperationKey == "" || awg.OperationKey == "" || xray.OperationKey == awg.OperationKey ||
		xray.Request.Protocol != "xray" || awg.Request.Protocol != "amneziawg" {
		return ErrInvalidRequest
	}
	a, b := xray.Candidate, awg.Candidate
	if xray.Request.UserID != awg.Request.UserID || a.ID != b.ID || a.NodeID != b.NodeID || a.PublicIP != b.PublicIP {
		return ErrLeaseConflict
	}
	ip, err := netip.ParseAddr(a.PublicIP)
	if err != nil || !ip.Is4() {
		return ErrInvalidRequest
	}
	if _, err := canonicalPublicIP(a.PublicIP); err != nil {
		return ErrInvalidRequest
	}
	for _, raw := range []string{xray.Request.UserID, a.ID, a.NodeID, xray.Request.Product, awg.Request.Product} {
		id, err := uuid.Parse(raw)
		if err != nil || id == uuid.Nil || id.String() != raw {
			return ErrInvalidRequest
		}
	}
	for _, input := range []LeaseRequest{xray, awg} {
		c, r := input.Candidate, input.Request
		if len(input.Candidates) != 0 || c.Scope != ScopePersonal || c.GroupID != "" || c.Capacity != 1 || c.SoftLimit != 0 {
			return ErrInvalidRequest
		}
		if _, ok := r.priority(c); !ok || !r.matchesPrivateGrant(c.Scope, c.ID, c.NodeID, requestFingerprint(r)) {
			return ErrNoAccess
		}
	}
	return nil
}
