package exitrights

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strconv"
	"strings"
)

// requestFingerprint is a compact normalized authorization identity, not a
// serialized lease snapshot. It lets a durable replay reject changed ACL/user
// material without storing the entire request document.
func requestFingerprint(request Request) string {
	var normalized strings.Builder
	appendPart := func(value string) {
		normalized.WriteString(strconv.Itoa(len(value)))
		normalized.WriteByte(':')
		normalized.WriteString(value)
		normalized.WriteByte(';')
	}
	for _, value := range []string{request.UserID, request.SquadID, request.PoolID, request.Product, request.Protocol} {
		appendPart(value)
	}
	sections := []struct {
		name   string
		values map[string]bool
	}{
		{"base", request.ACL.BaseProducts}, {"group", request.ACL.GroupProducts},
		{"personal", request.ACL.PersonalProducts}, {"denied", request.ACL.DeniedProducts},
		{"group-resource", request.ACL.GroupResourceIDs}, {"personal-resource", request.ACL.PersonalIDs},
		{"dedicated-node", request.ACL.DedicatedNodeIDs},
	}
	for _, section := range sections {
		appendPart(section.name)
		values := section.values
		keys := make([]string, 0, len(values))
		for key, enabled := range values {
			if enabled {
				keys = append(keys, key)
			}
		}
		// Keys can equal section names. Count only enabled entries, so the
		// boundary stays unambiguous even for an empty section.
		appendPart(strconv.Itoa(len(keys)))
		sort.Strings(keys)
		for _, key := range keys {
			appendPart(key)
		}
	}
	sum := sha256.Sum256([]byte(normalized.String()))
	return hex.EncodeToString(sum[:])
}
