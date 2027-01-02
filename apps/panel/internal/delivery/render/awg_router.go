package render

import (
	"errors"
	"net"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

// AWGRouterVersion identifies a confirmed delivery, not a reservation revision.
// Revisions are comparable only within the same device and binding.
type AWGRouterVersion struct {
	DeviceID  uuid.UUID `json:"deviceId"`
	BindingID uuid.UUID `json:"bindingId"`
	Revision  int64     `json:"deliveryRevision"`
}

// AWGRouterProfile is local to the owner. Both payloads include private
// material. Never send them to the panel or include them in status reports.
type AWGRouterProfile struct {
	Version AWGRouterVersion `json:"version"`
	Config  string           `json:"-"`
	QR      []byte           `json:"-"`
	Action  string           `json:"action"`
}

var errRouterVersion = errors.New("missing, stale or unrelated AWG device delivery")

// RouterProfile compares a newly confirmed profile with the last locally
// installed profile. It does not contact the router or attest installation.
func (c AWGClient) RouterProfile(publicKey string, version AWGRouterVersion, previous *AWGRouterProfile) (AWGRouterProfile, error) {
	if version.DeviceID == uuid.Nil || version.BindingID == uuid.Nil || version.Revision <= 0 {
		return AWGRouterProfile{}, errRouterVersion
	}
	if previous != nil {
		old := previous.Version
		if old.DeviceID != version.DeviceID || old.BindingID != version.BindingID || old.Revision <= 0 || version.Revision <= old.Revision || previous.Config == "" {
			return AWGRouterProfile{}, errRouterVersion
		}
	}
	config, qr, err := c.DeviceExport(publicKey)
	if err != nil {
		return AWGRouterProfile{}, err
	}
	action := "import"
	if previous != nil {
		switch {
		case previous.Config == config:
			action = "unchanged"
		case onlyEndpointChanged(previous.Config, config):
			action = "endpoint"
		default:
			action = "reimport"
		}
	}
	return AWGRouterProfile{Version: version, Config: config, QR: qr, Action: action}, nil
}

// Compare every byte outside the single Endpoint line. Changes to any
// other directive require full import, including future new directives.
func onlyEndpointChanged(old, next string) bool {
	const label = "\nEndpoint = "
	if strings.Count(old, label) != 1 || strings.Count(next, label) != 1 {
		return false
	}
	before, rest, _ := strings.Cut(old, label)
	endpoint, after, ok := strings.Cut(rest, "\n")
	if !ok {
		return false
	}
	host, port, err := net.SplitHostPort(endpoint)
	number, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || portErr != nil || number == 0 || !safeAWGExportHost(host) {
		return false
	}
	prefix, tail, _ := strings.Cut(next, label)
	_, suffix, ok := strings.Cut(tail, "\n")
	return ok && before == prefix && after == suffix
}
