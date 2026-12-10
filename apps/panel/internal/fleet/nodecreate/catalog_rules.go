package nodecreate

// ArtifactURL validates and canonicalizes a release file reference with the
// same identity rules that the node installer applies to pinned catalog rows.
func ArtifactURL(repo, tag, file, raw string) string { return canonicalAsset(repo, tag, file, raw) }

// CompareReleaseVersions follows shared/core-versions' partial order.
func CompareReleaseVersions(a, b string) (int, bool) { return comparison(a, b) }
