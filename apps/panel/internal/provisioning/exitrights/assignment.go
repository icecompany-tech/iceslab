package exitrights

// The durable record retains a fingerprint, not an ACL. Confirm only the
// exact single-product, single-resource grant that can be reconstructed from
// the record. Wider grants need independent durable evidence.
func (r Request) matchesPrivateGrant(scope Scope, candidateID, nodeID, digest string) bool {
	r.ACL = ACL{PersonalProducts: map[string]bool{r.Product: true}}
	switch scope {
	case ScopePersonal:
		r.ACL.PersonalIDs = map[string]bool{candidateID: true}
	case ScopeDedicated:
		r.ACL.DedicatedNodeIDs = map[string]bool{nodeID: true}
	case ScopeShared, ScopeGroup:
		return false
	default:
		return false
	}
	return requestFingerprint(r) == digest
}
