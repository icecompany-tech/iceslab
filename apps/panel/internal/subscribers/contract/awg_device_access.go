package contract

import (
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	userqueries "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users/sqlcgen"
)

// ErrAWGDeviceAccessDenied indicates that the requested binding is not safe for
// this subscriber's device. Treat any other error as a refusal to apply as well.
var ErrAWGDeviceAccessDenied = errors.New("AWG device access denied")

// ErrAWGDeviceAccessBusy indicates contention while fencing receipt authorization.
var ErrAWGDeviceAccessBusy = errors.New("AWG device access changed or is busy")

func awgDeviceSubscriberEligible(user userqueries.LiveUsersRow, now time.Time) bool {
	if user.Status != "active" || user.SubRevokedAt != nil ||
		(user.ExpireAt != nil && !now.Before(*user.ExpireAt)) || user.TrafficUsedBytes < 0 {
		return false
	}
	if limit := user.TrafficLimitBytes; limit != nil && (*limit < 0 || (*limit > 0 && user.TrafficUsedBytes >= *limit)) {
		return false
	}
	var protocols []string
	return json.Unmarshal(user.EnabledProtocols, &protocols) == nil && slices.Contains(protocols, "amneziawg")
}

// The push picks the last binding of each generation in port order. Count
// equally ranked bindings even if the squad can reach only one of them.
func awgDeviceServingBinding(bindings []catalog.ServedBinding, profileID, bindingID, nodeID uuid.UUID) (catalog.ServedBinding, bool) {
	for _, generation := range servedAWG(bindings)[nodeID] {
		if len(generation) == 0 {
			continue
		}
		last := generation[len(generation)-1]
		if last.ID != bindingID || last.ProfileID != profileID {
			continue
		}
		if last.Port <= 0 || last.Port > 65535 ||
			(last.AwgProtocol != nil && *last.AwgProtocol != 1 && *last.AwgProtocol != 3) ||
			(len(generation) > 1 && generation[len(generation)-2].Port == last.Port) {
			return catalog.ServedBinding{}, false
		}
		return last, true
	}
	return catalog.ServedBinding{}, false
}

func hasAWGDeviceUDP(sockets []catalog.PortBinding) bool {
	return slices.ContainsFunc(sockets, func(socket catalog.PortBinding) bool {
		return socket.Transport == "udp"
	})
}
func awgDeviceNetworksAgree(binding catalog.ServedBinding, subnets []string) bool {
	profile := servedAWGPool(catalog.ServedBinding{
		AWGProfileSubnet: binding.AWGProfileSubnet, AWGEffectiveSubnet: binding.AWGProfileSubnet,
	})
	if profile.subnet == "" || len(subnets) == 0 || servedAWGPool(binding) != profile {
		return false
	}
	for _, subnet := range subnets {
		effective := servedAWGPool(catalog.ServedBinding{
			AWGProfileSubnet: binding.AWGProfileSubnet, AWGEffectiveSubnet: subnet,
		})
		if effective != profile {
			return false
		}
	}
	return true
}
