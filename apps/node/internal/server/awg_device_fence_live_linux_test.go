//go:build linux

package server

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/amneziawg"
)

func TestAWGDeviceFenceDriver(t *testing.T) {
	if os.Getenv("ICESLAB_AWG_FENCE_LAB") != "1" || os.Getenv("ICESLAB_AWG_FENCE_DRIVER") != "1" {
		t.Skip("isolated AWG device fence lab only")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	checkAWGFenceDriverNamespace(t)

	gate, err := amneziawg.NewNFTDeviceFence(t.Context(), "awg0", os.Getenv("ICESLAB_AWG_FENCE_NFT_SHA256"))
	if err != nil {
		t.Fatal("could not open the isolated nftables driver")
	}
	defer func() {
		if gate.Close() != nil {
			t.Error("could not close the nftables driver")
		}
	}()

	logger := slog.New(slog.DiscardHandler)
	pld, trusted := shutdownTLS(t)
	profile, binding := uuid.MustParse(awgHTTPProfile), uuid.MustParse(awgHTTPBinding)
	opt, err := NewAWGDevicesConfig(profile, binding, amneziawg.Config{
		Inbound:     amneziawg.InboundConfig{Interface: "awg0"},
		ConfigPath:  filepath.Join(t.TempDir(), "awg0.conf"),
		MultiDevice: true,
	}, logger)
	if err != nil {
		t.Fatal("could not create the synthetic AWG adapter")
	}
	a := opt.Adapter()
	inbound, err := json.Marshal(map[string]any{
		"inboundId": awgHTTPBinding, "subnet": "10.77.0.0/24", "serverPrivateKey": awgHTTPTestKey(0),
		"obfuscation": map[string]int{"jc": 4, "jmin": 40, "jmax": 70, "s1": 72, "s2": 56, "h1": 100, "h2": 200, "h3": 300, "h4": 400},
	})
	if err != nil || a.ApplyInbound(51820, inbound) != nil {
		t.Fatal("could not apply the synthetic AWG 1.x binding")
	}
	leased, err := opt.WithDeviceLeases(t.Context(), gate)
	if err != nil {
		t.Fatal("could not enroll the synthetic AWG binding")
	}
	url := startAWGDevicesTestServer(t, Config{Logger: logger, Payload: pld, Adapters: []core.CoreAdapter{a}, AWGDevices: leased})
	transport := &http.Transport{TLSClientConfig: trusted, DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second}

	const ownerB = "aaaaaaaa-0000-4000-8000-000000000006"
	const ipA, ipB = "10.77.0.11", "10.77.0.12"
	userA, userB := uuid.MustParse(awgHTTPUser), uuid.MustParse(ownerB)
	devicesA := awgHTTPTestDevices()
	devicesA[0]["allowedIp"] = ipA
	devicesB := []map[string]string{{
		"deviceId": "aaaaaaaa-0000-4000-8000-000000000007", "publicKey": awgHTTPTestKey(5), "allowedIp": ipB,
	}}
	snapshotA := awgHTTPTestBodyForAdapter(t, a, awgHTTPProfile, awgHTTPBinding, 1, devicesA)
	snapshotB := strings.Replace(string(awgHTTPTestBodyForAdapter(t, a, awgHTTPProfile, awgHTTPBinding, 1, devicesB)), awgHTTPUser, ownerB, 1)
	withdrawB := strings.Replace(string(awgHTTPTestBody(t, awgHTTPProfile, awgHTTPBinding, 2, []map[string]string{})), awgHTTPUser, ownerB, 1)

	send := func(path string, body []byte, status int, owner uuid.UUID, version, expiry int64) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal("could not build the synthetic mTLS request")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal("synthetic mTLS request failed")
		}
		data, err := io.ReadAll(resp.Body)
		if errors.Join(err, resp.Body.Close()) != nil {
			t.Fatal("could not read the synthetic mTLS response")
		}
		if resp.StatusCode != status {
			t.Fatalf("status %d, wanted %d", resp.StatusCode, status)
		}
		for _, private := range []string{devicesA[0]["publicKey"], devicesB[0]["publicKey"], ipA, ipB} {
			if bytes.Contains(data, []byte(private)) {
				t.Fatal("device data leaked in response")
			}
		}
		if status != http.StatusOK {
			return
		}
		keys := []string{"ok", "userId", "profileId", "bindingId", "version", "digest", "expiresAt"}
		if _, err := readAWGDevicesObjectOptional(data, keys); err != nil {
			t.Fatal("unexpected lease receipt fields")
		}
		var ack struct {
			awgDevicesReceipt
			ExpiresAt *int64 `json:"expiresAt"`
		}
		sum := sha256.Sum256(body)
		want := awgDevicesReceipt{OK: true, UserID: owner, ProfileID: profile, BindingID: binding, Version: version, Digest: hex.EncodeToString(sum[:])}
		if json.Unmarshal(data, &ack) != nil || ack.awgDevicesReceipt != want || ack.ExpiresAt == nil || *ack.ExpiresAt != expiry {
			t.Fatal("lease receipt did not match the exact request")
		}
	}
	send(awgDevicesReconcilePath, snapshotA, http.StatusNotFound, uuid.Nil, 0, 0)

	await := bufio.NewReader(os.Stdin)
	waitFor := func(command string) {
		t.Helper()
		line, err := await.ReadSlice('\n')
		if err != nil || string(line) != command+"\n" {
			t.Fatalf("expected runner command %s", command)
		}
	}
	waitUntil := func(cutoff int64) {
		time.Sleep(time.Until(time.Unix(cutoff, 0)))
	}

	now := time.Now().Unix()
	first, renewed, neighbor := now+9, now+17, now+80
	initialA := []byte(awgLeaseTestBody(string(snapshotA), 0, first))
	initialB := []byte(awgLeaseTestBody(snapshotB, 0, neighbor))
	send(awgDeviceLeasePath, initialA, http.StatusOK, userA, 1, first)
	send(awgDeviceLeasePath, initialB, http.StatusOK, userB, 1, neighbor)
	if time.Now().Unix() >= first {
		t.Fatal("initial lease expired before the packet probes")
	}
	fmt.Printf("DRIVER active %d %d %d\n", first, renewed, neighbor)

	waitFor("renew")
	if time.Now().Unix() >= first {
		t.Fatal("renewal arrived after the initial cutoff")
	}
	renewal := []byte(awgLeaseTestBody(string(snapshotA), first, renewed))
	send(awgDeviceLeasePath, renewal, http.StatusOK, userA, 1, renewed)
	fmt.Println("DRIVER renewed")

	waitFor("replay")
	waitUntil(first)
	if time.Now().Unix() >= renewed {
		t.Fatal("receipt replay arrived after the renewed cutoff")
	}
	send(awgDeviceLeasePath, renewal, http.StatusOK, userA, 1, renewed)
	send(awgDeviceLeasePath, append(bytes.Clone(renewal), ' '), http.StatusConflict, uuid.Nil, 0, 0)
	wrongPrevious := []byte(awgLeaseTestBody(string(snapshotA), first-1, renewed))
	send(awgDeviceLeasePath, wrongPrevious, http.StatusConflict, uuid.Nil, 0, 0)
	if time.Now().Unix() >= renewed {
		t.Fatal("replay checks outlasted the renewed lease")
	}
	fmt.Println("DRIVER replayed")

	waitFor("expire")
	waitUntil(renewed)
	expiredReplay := []byte(awgLeaseTestBody(string(snapshotA), 0, time.Now().Unix()+30))
	send(awgDeviceLeasePath, expiredReplay, http.StatusConflict, uuid.Nil, 0, 0)
	send(awgDeviceLeasePath, initialB, http.StatusOK, userB, 1, neighbor)
	fmt.Println("DRIVER expired")

	waitFor("revoke")
	send(awgDeviceLeasePath, []byte(awgLeaseTestBody(withdrawB, 0, 0)), http.StatusOK, userB, 2, 0)
	send(awgDeviceLeasePath, initialB, http.StatusConflict, uuid.Nil, 0, 0)
	fmt.Println("DRIVER revoked")
	waitFor("finish")
}

func checkAWGFenceDriverNamespace(t *testing.T) {
	t.Helper()
	for _, kind := range []string{"net", "user", "mnt"} {
		parent := os.Getenv("parent_" + kind)
		current, err := os.Readlink("/proc/thread-self/ns/" + kind)
		if os.Geteuid() != 0 || parent == "" || err != nil || current == parent {
			t.Fatal("namespace boundary missing")
		}
	}
	iface := "awg0"
	if os.Getenv("ICESLAB_E4_AWG_GENERATION") == "lease" && os.Getenv("ICESLAB_E4_AWG3_TUNNEL") == "1" {
		iface = amneziawg.V3Interface
	}
	want := map[string]bool{"lo": true, iface: true, "out0": true}
	dual := os.Getenv("ICESLAB_E4_AWG_DUAL_TUNNEL") == "1"
	ab := os.Getenv("ICESLAB_E4_AWG_AB") == "1"
	if ab {
		if dual || iface != "awg0" || os.Getenv("ICESLAB_E4_AWG_TUNNEL") != "1" || os.Getenv("ICESLAB_E4_AWG_GENERATION") != "lease" || os.Getenv("ICESLAB_E4_AWG_PAIRED") != "1" {
			t.Fatal("invalid A/B namespace")
		}
		want["obs0"] = true
	}
	if dual {
		want["out1"], want["out2"], want["obs0"], want["awg3"] = true, true, true, true
	}
	if os.Getenv("ICESLAB_E4_AWG_TUNNEL") == "1" && os.Getenv("ICESLAB_E4_AWG_GENERATION") == "lease" {
		want["out1"] = true
	}
	links, err := net.Interfaces()
	if err != nil || len(links) != len(want) {
		t.Fatal("unexpected isolated interface count")
	}
	for _, link := range links {
		if !want[link.Name] || link.Index <= 0 {
			t.Fatal("unexpected interface in the isolated router")
		}
		delete(want, link.Name)
	}
	prefixes := map[string]string{iface: "10.77.0.1/24"}
	if ab {
		prefixes = map[string]string{"awg0": "10.66.66.1/24", "obs0": "192.0.2.17/30"}
	}
	if dual {
		prefixes = map[string]string{"awg0": "10.66.66.1/24", "awg3": "10.77.77.1/24", "obs0": "198.51.100.1/30"}
	}
	for name, prefix := range prefixes {
		link, err := net.InterfaceByName(name)
		if err != nil {
			t.Fatal("isolated link unavailable")
		}
		addresses, err := link.Addrs()
		if err != nil {
			t.Fatal("check isolated addresses")
		}
		found := false
		for _, address := range addresses {
			if address.String() == prefix {
				found = true
			}
		}
		if !found {
			t.Fatal("isolated prefix unavailable")
		}
	}
	for _, family := range []string{"-4", "-6"} {
		out, err := exec.CommandContext(t.Context(), "/usr/sbin/ip", family, "route", "show", "table", "all", "default").Output()
		if err != nil || len(bytes.TrimSpace(out)) != 0 {
			t.Fatal("could not confirm absence of default routes")
		}
	}
}
