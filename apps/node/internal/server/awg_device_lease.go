package server

import (
	"encoding/json"
	"errors"
	"net/netip"
	"time"
	"unicode/utf8"
)

const awgDeviceLeasePath = "/v3/reconcileAWGDevices"

var errLeaseReceiptOnly = errors.New("only an exact AWG receipt may be read")

type awgDeviceLeaseCommand struct {
	snapshot                     awgDevicesCommand
	previousExpiresAt, expiresAt int64
}

func decodeAWGDeviceLease(raw []byte, now time.Time) (awgDeviceLeaseCommand, error) {
	var c awgDeviceLeaseCommand
	if !utf8.Valid(raw) {
		return c, errAWGDevicesBody
	}
	fields, err := readAWGDevicesObjectOptional(raw, []string{"snapshot", "previousExpiresAt", "expiresAt"})
	if err != nil {
		return c, err
	}
	c.snapshot, err = decodeAWGDevices(fields["snapshot"])
	if err != nil || json.Unmarshal(fields["previousExpiresAt"], &c.previousExpiresAt) != nil || json.Unmarshal(fields["expiresAt"], &c.expiresAt) != nil {
		return c, errAWGDevicesBody
	}
	if len(c.snapshot.devices) == 0 {
		if c.previousExpiresAt != 0 || c.expiresAt != 0 {
			return c, errAWGDevicesBody
		}
		return c, nil
	}
	t := now.Unix()
	if t <= 0 || c.expiresAt <= t || c.expiresAt > t+120 ||
		c.previousExpiresAt != 0 && (c.previousExpiresAt < 0 || c.previousExpiresAt >= c.expiresAt || c.expiresAt-c.previousExpiresAt >= 120) {
		return c, errAWGDevicesBody
	}
	for _, peer := range c.snapshot.devices {
		ip, err := netip.ParseAddr(peer.AllowedIP)
		if err != nil || !ip.Is4() || !ip.IsPrivate() {
			return c, errAWGDevicesBody
		}
	}
	if c.previousExpiresAt > 0 && c.previousExpiresAt <= t {
		return c, errLeaseReceiptOnly
	}
	return c, nil
}
