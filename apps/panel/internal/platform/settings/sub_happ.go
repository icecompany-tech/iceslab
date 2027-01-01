package settings

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
)

// HappMigration limits token-bearing addresses to two preconfigured HTTPS
// destinations. A snapshot can select the primary but cannot supply a backup.
type HappMigration struct {
	provider, primary, backup string
}

var happID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
var happLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func happHost(host string) bool {
	name, port, hasPort := strings.Cut(host, ":")
	if len(host) > 253 || !strings.Contains(name, ".") {
		return false
	}
	if hasPort {
		n, e := strconv.Atoi(port)
		if e != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return false
		}
	}
	for label := range strings.SplitSeq(name, ".") {
		if !happLabel.MatchString(label) {
			return false
		}
	}
	// Exclude IP literals and numeric browser host aliases.
	return name[strings.LastIndexByte(name, '.')+1] >= 'a'
}

func readHappMigration(lookup func(string) (string, bool)) (*HappMigration, error) {
	id, hasID := lookup("SUB_HAPP_PROVIDER_ID")
	primary, hasPrimary := lookup("SUB_HAPP_NEW_HOST")
	backup, hasBackup := lookup("SUB_HAPP_FALLBACK_HOST")
	if !hasID && !hasPrimary && !hasBackup {
		return nil, nil
	}
	if !hasID || !hasPrimary || !hasBackup || !happID.MatchString(id) || !happHost(primary) || !happHost(backup) {
		return nil, errors.New("Happ migration requires SUB_HAPP_PROVIDER_ID and two valid DNS hosts in SUB_HAPP_NEW_HOST and SUB_HAPP_FALLBACK_HOST")
	}
	p, _, _ := strings.Cut(primary, ":")
	b, _, _ := strings.Cut(backup, ":")
	if p == b {
		return nil, errors.New("Happ migration requires distinct primary and fallback domains")
	}
	return &HappMigration{provider: id, primary: primary, backup: backup}, nil
}

// Destinations returns no addresses until the operator selects the pinned host.
func (m *HappMigration) Destinations(host string) (primary, backup, provider string) {
	if m == nil || m.provider == "" || !strings.EqualFold(host, m.primary) {
		return "", "", ""
	}
	return "https://" + m.primary, "https://" + m.backup, m.provider
}
