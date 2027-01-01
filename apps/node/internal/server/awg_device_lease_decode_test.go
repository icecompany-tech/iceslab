package server

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func awgLeaseTestBody(snapshot string, previous, expires int64) string {
	return fmt.Sprintf(`{"snapshot":%s,"previousExpiresAt":%d,"expiresAt":%d}`, snapshot, previous, expires)
}

func TestDecodeAWGDeviceLeaseTime(t *testing.T) {
	now := time.Unix(1800000000, 900000000).UTC()
	unix := now.Unix()
	devices := awgHTTPTestDevices()
	grant := string(awgHTTPTestBody(t, awgHTTPProfile, awgHTTPBinding, 7, devices))
	revoke := string(awgHTTPTestBody(t, awgHTTPProfile, awgHTTPBinding, 8, []map[string]string{}))

	for _, tc := range []struct {
		name             string
		snapshot         string
		previous, expiry int64
		version          int64
	}{
		{"first expires next second", grant, 0, unix + 1, 7},
		{"first at TTL limit", grant, 0, unix + 120, 7},
		{"renewal at TTL limit", grant, unix + 119, unix + 120, 7},
		{"empty withdrawal", revoke, 0, 0, 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd, err := decodeAWGDeviceLease([]byte(awgLeaseTestBody(tc.snapshot, tc.previous, tc.expiry)), now)
			if err != nil {
				t.Fatal("valid v3 envelope refused")
			}
			if cmd.previousExpiresAt != tc.previous || cmd.expiresAt != tc.expiry {
				t.Fatal("wrong lease timestamps")
			}
			snapshot := cmd.snapshot
			if snapshot.user.String() != awgHTTPUser || snapshot.profile.String() != awgHTTPProfile ||
				snapshot.binding.String() != awgHTTPBinding || snapshot.version != tc.version {
				t.Fatal("wrong snapshot scope or version")
			}
			if tc.expiry == 0 {
				if snapshot.devices == nil || len(snapshot.devices) != 0 || snapshot.bindingDigest != "" {
					t.Fatal("explicit empty withdrawal was not preserved")
				}
				return
			}
			if snapshot.bindingDigest != strings.Repeat("a", 64) || len(snapshot.devices) != 1 {
				t.Fatal("wrong binding digest or device count")
			}
			got, want := snapshot.devices[0], devices[0]
			if got.DeviceID != want["deviceId"] || got.PublicKey != want["publicKey"] || got.AllowedIP != want["allowedIp"] {
				t.Fatal("wrong decoded device")
			}
		})
	}

	for _, tc := range []struct {
		name             string
		snapshot         string
		previous, expiry int64
	}{
		{"grant without expiry", grant, 0, 0},
		{"expiry in past", grant, 0, unix - 1},
		{"expiry equal to now", grant, 0, unix},
		{"expiry beyond TTL", grant, 0, unix + 121},
		{"negative predecessor", grant, -1, unix + 20},
		{"expired predecessor", grant, unix - 1, unix + 20},
		{"predecessor equal to now", grant, unix, unix + 20},
		{"predecessor equal to expiry", grant, unix + 20, unix + 20},
		{"predecessor after expiry", grant, unix + 21, unix + 20},
		{"withdrawal with predecessor", revoke, unix + 10, 0},
		{"withdrawal with expiry", revoke, 0, unix + 20},
		{"withdrawal with renewal", revoke, unix + 10, unix + 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decodeAWGDeviceLease([]byte(awgLeaseTestBody(tc.snapshot, tc.previous, tc.expiry)), now); err == nil {
				t.Fatal("invalid lease times accepted")
			}
		})
	}
}

func TestDecodeAWGDeviceLeaseStrictBody(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	grant := string(awgHTTPTestBody(t, awgHTTPProfile, awgHTTPBinding, 7, awgHTTPTestDevices()))
	revoke := string(awgHTTPTestBody(t, awgHTTPProfile, awgHTTPBinding, 8, []map[string]string{}))
	valid := awgLeaseTestBody(grant, 0, now.Unix()+60)
	validRevoke := awgLeaseTestBody(revoke, 0, 0)
	deviceField := `"deviceId":"` + awgHTTPDevice + `",`
	expiryField := fmt.Sprintf(`"expiresAt":%d`, now.Unix()+60)
	for name, raw := range map[string]string{
		"empty":                     "",
		"unparseable":               valid[:len(valid)-1],
		"trailing JSON":             valid + "{}",
		"missing snapshot":          strings.Replace(valid, `"snapshot":`+grant+",", "", 1),
		"missing predecessor":       strings.Replace(valid, `"previousExpiresAt":0,`, "", 1),
		"missing expiry":            strings.Replace(valid, ","+expiryField, "", 1),
		"unknown envelope field":    strings.Replace(valid, "{", `{"extra":0,`, 1),
		"wrong key case":            strings.Replace(valid, `"expiresAt"`, `"ExpiresAt"`, 1),
		"duplicate snapshot":        strings.Replace(valid, "{", `{"snapshot":`+grant+",", 1),
		"duplicate predecessor":     strings.Replace(valid, "{", `{"previousExpiresAt":0,`, 1),
		"duplicate expiry":          strings.Replace(valid, "{", "{"+expiryField+",", 1),
		"null snapshot":             strings.Replace(valid, grant, "null", 1),
		"array snapshot":            strings.Replace(valid, grant, "[]", 1),
		"null predecessor":          strings.Replace(valid, `"previousExpiresAt":0`, `"previousExpiresAt":null`, 1),
		"null expiry on withdrawal": strings.Replace(validRevoke, `"expiresAt":0`, `"expiresAt":null`, 1),
		"quoted predecessor":        strings.Replace(valid, `"previousExpiresAt":0`, `"previousExpiresAt":"0"`, 1),
		"fractional expiry":         strings.Replace(valid, expiryField, expiryField+".0", 1),
		"expiry outside int64":      strings.Replace(valid, expiryField, `"expiresAt":9223372036854775808`, 1),
		"unknown snapshot field":    strings.Replace(valid, grant, `{"extra":0,`+grant[1:], 1),
		"duplicate nested version":  strings.Replace(valid, `"version":7`, `"version":7,"version":7`, 1),
		"missing nested version":    strings.Replace(valid, `,"version":7`, "", 1),
		"unknown device field":      strings.Replace(valid, deviceField, `"extra":0,`+deviceField, 1),
		"duplicate device field":    strings.Replace(valid, deviceField, deviceField+deviceField, 1),
		"missing device ID":         strings.Replace(valid, deviceField, "", 1),
		"null devices on revoke":    strings.Replace(validRevoke, `"devices":[]`, `"devices":null`, 1),
		"missing devices on revoke": strings.Replace(validRevoke, `"devices":[],`, "", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := decodeAWGDeviceLease([]byte(raw), now); err == nil {
				t.Fatal("invalid v3 body accepted")
			}
		})
	}
}

func TestDecodeAWGDeviceLeasePrivateIPv4(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	for _, tc := range []struct {
		ip   string
		want bool
	}{
		{"10.0.0.2", true},
		{"172.16.0.2", true},
		{"172.31.0.2", true},
		{"192.168.0.2", true},
		{"172.32.0.2", false},
		{"192.0.2.2", false},
		{"100.64.0.2", false},
		{"127.0.0.2", false},
		{"10.0.0.2/32", false},
		{"10.0.0.999", false},
		{"::ffff:10.0.0.2", false},
		{"fd00::2", false},
	} {
		t.Run(tc.ip, func(t *testing.T) {
			devices := awgHTTPTestDevicesWithPSK(t, 2)
			devices[1]["allowedIp"] = tc.ip
			snapshot := awgHTTPTestBody(t, awgHTTPProfile, awgHTTPBinding, 7, devices)
			raw := awgLeaseTestBody(string(snapshot), 0, now.Unix()+60)
			cmd, err := decodeAWGDeviceLease([]byte(raw), now)
			if (err == nil) != tc.want {
				t.Fatalf("lease acceptance differs from expected private IPv4 result %t", tc.want)
			}
			if tc.want && (len(cmd.snapshot.devices) != 2 || cmd.snapshot.devices[1].AllowedIP != tc.ip ||
				cmd.snapshot.devices[1].PSKSHA256 != devices[1]["pskSha256"]) {
				t.Fatal("second device's IP or PSK fingerprint changed")
			}
		})
	}
}

func TestDecodeAWGDeviceLeaseVersionIsolation(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	v2 := awgHTTPTestBody(t, awgHTTPProfile, awgHTTPBinding, 7, awgHTTPTestDevices())
	v3 := []byte(awgLeaseTestBody(string(v2), 0, now.Unix()+60))
	if _, err := decodeAWGDevices(v2); err != nil {
		t.Fatal("existing v2 body refused by the v2 decoder")
	}
	if _, err := decodeAWGDeviceLease(v3, now); err != nil {
		t.Fatal("valid v3 body refused by the v3 decoder")
	}
	if _, err := decodeAWGDeviceLease(v2, now); err == nil {
		t.Fatal("v3 decoder accepted the old v2 body")
	}
	if _, err := decodeAWGDevices(v3); err == nil {
		t.Fatal("v2 decoder accepted the v3 body")
	}
}
