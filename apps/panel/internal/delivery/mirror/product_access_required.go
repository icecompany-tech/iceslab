package mirror

// RequireProductAccess pins this reader to product-aware snapshots even before
// it has seen its first catalog. Call once on a new mirror before polling.
func (m *Mirror) RequireProductAccess() {
	m.requireProductAccess.Store(true)
}
