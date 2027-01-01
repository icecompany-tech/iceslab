//go:build linux

package amneziawg

import (
	"context"
	"crypto/ecdh"
	"encoding/base64"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
)

// The simulated interface state changes only on a successful syncconf. This
// keeps the kernel table independent of the config file and the adapter cache.
type peerDevice struct {
	table         map[string]string
	fail          bool
	ignore        bool
	publicKey     string
	port          int
	writes        int
	removals      int
	ignoreRemoval bool
}

func attachPeerDevice(t *testing.T, a *Adapter) *peerDevice {
	t.Helper()
	priv, _ := base64.StdEncoding.DecodeString(a.cfg.Inbound.PrivateKey)
	key, err := ecdh.X25519().NewPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	d := &peerDevice{table: map[string]string{}, publicKey: base64.StdEncoding.EncodeToString(key.PublicKey().Bytes()), port: a.cfg.Inbound.withDefaults().ListenPort}
	a.cfg.AwgBin, a.cfg.AwgQuickBin = "fixture-awg", "fixture-quick"
	a.cfg.runCmd = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		switch args[0] {
		case "set":
			if len(args) != 5 || args[1] != a.cfg.Inbound.Interface || args[2] != "peer" || args[4] != "remove" {
				t.Fatal("unexpected targeted peer command")
			}
			d.removals++
			if !d.ignoreRemoval {
				delete(d.table, args[3])
			}
			return nil, nil
		case "strip":
			return os.ReadFile(args[1])
		case "syncconf":
			d.writes++
			if d.fail {
				return nil, errors.New("temporary device refusal")
			}
			if d.ignore {
				return nil, nil
			}
			data, err := os.ReadFile(args[2])
			if err != nil {
				return nil, err
			}
			next := map[string]string{}
			var peerKey string
			for line := range strings.SplitSeq(string(data), "\n") {
				k, v, ok := strings.Cut(line, " = ")
				if !ok {
					continue
				}
				switch k {
				case "PublicKey":
					peerKey = v
				case "AllowedIPs":
					next[peerKey] = v
				}
			}
			d.table = next
			return nil, nil
		case "show":
			if len(args) != 3 {
				t.Fatal("unexpected WireGuard query")
			}
			switch args[2] {
			case "public-key":
				return []byte(d.publicKey), nil
			case "listen-port":
				return []byte(strconv.Itoa(d.port)), nil
			case "allowed-ips":
				var buf strings.Builder
				for k, v := range d.table {
					buf.WriteString(k + "\t" + v + "\n")
				}
				return []byte(buf.String()), nil
			}
		}
		t.Fatalf("unexpected peer operation %q", args[0])
		return nil, nil
	}
	return d
}

func TestReconcileActualWireGuardTablesAndGenerationScope(t *testing.T) {
	a, _ := twoInterfaceAdapter(t)
	if err := a.ApplyInbound(51820, inboundJSON(t, "first", 1, nil)); err != nil {
		t.Fatal(err)
	}
	if err := a.ApplyInbound(51830, inboundJSON(t, "third", 3, fixtureWire(t))); err != nil {
		t.Fatal(err)
	}
	first, third := attachPeerDevice(t, a), attachPeerDevice(t, a.v3)
	oldAbsent := peerInterfaceAbsent
	peerInterfaceAbsent = func(string) bool { return false }
	t.Cleanup(func() { peerInterfaceAbsent = oldAbsent })
	alice := core.User{UserID: "a", AmneziaWGPublicKey: testWGPubKeyA, AmneziaWGAllowedIP: "10.66.66.2", AmneziaWGAllowedIP3: "10.67.67.2"}
	bob := core.User{UserID: "b", AmneziaWGPublicKey: testWGPubKeyB, AmneziaWGAllowedIP: "10.66.66.3", AmneziaWGAllowedIP3: "10.67.67.3"}
	both := []string{"first", "third"}
	require := func(want bool, u core.User, ids []string, recover bool) {
		t.Helper()
		err := a.SetUserAccess(u, ids, recover)
		if (err == nil) != want {
			t.Fatalf("desired scope %v: %v", ids, err)
		}
	}
	neighbor := func() {
		t.Helper()
		if first.table[testWGPubKeyB] != "10.66.66.3/32" || third.table[testWGPubKeyB] != "10.67.67.3/32" {
			t.Fatal("unrelated peer changed")
		}
	}
	require(true, bob, both, false)
	require(true, alice, []string{"first"}, false)
	if _, ok := third.table[testWGPubKeyA]; ok {
		t.Fatal("1.x grant reached 3.1")
	}
	third.fail = true
	require(false, alice, []string{"third"}, false)
	if len(first.table) != 1 || len(third.table) != 1 {
		t.Fatal("partial transition was acknowledged in the wrong generation")
	}
	neighbor()
	third.fail = false
	require(true, alice, []string{"third"}, true)
	if !a.UserAccessMatches(alice, []string{"third"}) || third.table[testWGPubKeyA] != "10.67.67.2/32" {
		t.Fatal("3.1 recovery did not reach the device")
	}
	before := third.writes
	if a.UserAccessMatches(alice, []string{"retired"}) || third.writes != before {
		t.Fatal("old binding was confirmed or readback changed the interface")
	}
	third.port++
	if a.UserAccessMatches(alice, []string{"third"}) {
		t.Fatal("accepted another listen port")
	}
	third.port--
	goodKey := third.publicKey
	third.publicKey = "wrong"
	if a.UserAccessMatches(alice, []string{"third"}) {
		t.Fatal("accepted another server key")
	}
	third.publicKey = goodKey
	third.table[testWGPubKeyA] = "10.67.67.9/32"
	if a.UserAccessMatches(alice, []string{"third"}) {
		t.Fatal("cached ACK missed kernel drift")
	}
	require(true, alice, []string{"third"}, true)
	third.ignore = true
	third.ignoreRemoval = true
	require(false, alice, nil, false)
	if third.table[testWGPubKeyA] != "10.67.67.2/32" || a.UserAccessMatches(alice, nil) {
		t.Fatal("reported removal before kernel applied it")
	}
	neighbor()
	third.ignore = false
	third.ignoreRemoval = false
	require(true, alice, nil, true)
	if !a.UserAccessMatches(alice, nil) || len(third.table) != 1 {
		t.Fatal("retry did not remove peer")
	}
	neighbor()
	for _, addr := range []string{"10.66.66.2", "10.67.67.0", "10.67.67.1", "10.67.67.255", "10.67.67.3", "10.67.67.4/24", "::1/128"} {
		u := alice
		u.AmneziaWGAllowedIP3 = addr
		require(false, u, []string{"third"}, false)
		neighbor()
	}
	u := alice
	u.AmneziaWGPublicKey = bob.AmneziaWGPublicKey
	require(false, u, both, false)
	neighbor()
	// Imported state can already assign one key to two user IDs. A remove
	// cannot be confirmed while that same key remains with the other user.
	a.v3.peers[alice.UserID] = a.v3.peers[bob.UserID]
	require(false, alice, nil, false)
	neighbor()
	if _, ok := a.v3.peers[alice.UserID]; !ok {
		t.Fatal("lost legacy shared-key ownership evidence")
	}
	delete(a.v3.peers, alice.UserID)
	u = alice
	u.AmneziaWGAllowedIP3 = ""
	require(false, u, []string{"third"}, false)
	neighbor()
}

// The test driver reports success on awg3 without installing the new key.
// A correct on-disk config alone cannot acknowledge the rotation.
func TestAWGAccountRotationNeedsBothReadbacks(t *testing.T) {
	a, _ := twoInterfaceAdapter(t)
	if a.ApplyInbound(51820, inboundJSON(t, "first", 1, nil)) != nil ||
		a.ApplyInbound(51830, inboundJSON(t, "third", 3, fixtureWire(t))) != nil {
		t.Fatal("prepare both generations")
	}
	first, third := attachPeerDevice(t, a), attachPeerDevice(t, a.v3)
	both := []string{"first", "third"}
	old := core.User{UserID: "a", AmneziaWGPublicKey: testWGPubKeyA, AmneziaWGAllowedIP: "10.66.66.2", AmneziaWGAllowedIP3: "10.67.67.2"}
	neighbor := core.User{UserID: "b", AmneziaWGPublicKey: testWGPubKeyB, AmneziaWGAllowedIP: "10.66.66.3", AmneziaWGAllowedIP3: "10.67.67.3"}
	next := old
	next.AmneziaWGPublicKey = testWGPubKeyC
	check := func(firstKey, thirdKey string) {
		t.Helper()
		if len(first.table) != 2 || len(third.table) != 2 ||
			first.table[firstKey] != old.AmneziaWGAllowedIP+"/32" || third.table[thirdKey] != old.AmneziaWGAllowedIP3+"/32" ||
			first.table[testWGPubKeyB] != neighbor.AmneziaWGAllowedIP+"/32" || third.table[testWGPubKeyB] != neighbor.AmneziaWGAllowedIP3+"/32" {
			t.Fatal("wrong account keys, peer addresses or neighbor membership")
		}
	}
	if a.SetUserAccess(neighbor, both, false) != nil || a.SetUserAccess(old, both, false) != nil || !a.UserAccessMatches(old, both) {
		t.Fatal("initial pair")
	}
	check(testWGPubKeyA, testWGPubKeyA)
	third.ignore = true
	if a.SetUserAccess(next, both, false) == nil || a.UserAccessMatches(next, both) || a.UserAccessMatches(old, both) {
		t.Fatal("partial rotation acknowledged")
	}
	if first.removals != 0 || third.removals != 1 || len(first.table) != 2 || first.table[testWGPubKeyC] != "10.66.66.2/32" ||
		len(third.table) != 1 || first.table[testWGPubKeyB] != "10.66.66.3/32" || third.table[testWGPubKeyB] != "10.67.67.3/32" {
		t.Fatal("previous key survived partial rotation or neighbor changed")
	}
	for _, path := range []string{a.cfg.ConfigPath, a.v3.cfg.ConfigPath} {
		conf, err := os.ReadFile(path)
		if err != nil || strings.Contains(string(conf), testWGPubKeyA) || !strings.Contains(string(conf), testWGPubKeyC) ||
			!strings.Contains(string(conf), testWGPubKeyB) {
			t.Fatal("missing current configuration during partial delivery")
		}
	}
	third.ignore = false
	if a.SetUserAccess(next, both, true) != nil || !a.UserAccessMatches(next, both) ||
		a.UserAccessMatches(old, both) || !a.UserAccessMatches(neighbor, both) {
		t.Fatal("rotation recovery")
	}
	check(testWGPubKeyC, testWGPubKeyC)
	w1, w3 := first.writes, third.writes
	if a.SetUserAccess(next, both, false) != nil || first.writes != w1 || third.writes != w3 {
		t.Fatal("confirmed rotation replay rewrote peers")
	}
	check(testWGPubKeyC, testWGPubKeyC)
}

func TestAWGAccountRetiredKeyRequiresExactPriorState(t *testing.T) {
	for _, mode := range []string{"no-change", "server", "port", "other-peer", "other-address", "shared-address", "withdrawal", "ignored-removal", "failed-sync", "read-only"} {
		t.Run(mode, func(t *testing.T) {
			a, _ := twoInterfaceAdapter(t)
			if a.ApplyInbound(51820, inboundJSON(t, "first", 1, nil)) != nil {
				t.Fatal("prepare first")
			}
			// Model just this managed interface. Its sibling is not configured.
			a.v3 = nil
			device := attachPeerDevice(t, a)
			ids := []string{"first"}
			old := core.User{UserID: "a", AmneziaWGPublicKey: testWGPubKeyA, AmneziaWGAllowedIP: "10.66.66.2"}
			other := core.User{UserID: "b", AmneziaWGPublicKey: testWGPubKeyB, AmneziaWGAllowedIP: "10.66.66.3"}
			if a.SetUserAccess(old, ids, false) != nil || a.SetUserAccess(other, ids, false) != nil {
				t.Fatal("initial state")
			}
			next := old
			next.AmneziaWGPublicKey = testWGPubKeyC
			device.ignore = true
			wantRemoval := 0
			switch mode {
			case "no-change":
				next = old
				device.table[testWGPubKeyA] = "10.66.66.6/32"
			case "server":
				device.publicKey = "wrong"
			case "port":
				device.port++
			case "other-peer":
				device.table[testWGPubKeyB] = "10.66.66.4/32"
			case "other-address":
				device.table[testWGPubKeyA] = "10.66.66.5/32"
			case "shared-address":
				// A legacy collision is ambiguous even when the live table matches.
				peer := a.peers[other.UserID]
				peer.AllowedIP = device.table[testWGPubKeyA]
				a.peers[other.UserID] = peer
				device.table[testWGPubKeyB] = peer.AllowedIP
				next.AmneziaWGAllowedIP = "10.66.66.4"
			case "withdrawal":
				ids = nil
				wantRemoval = 1
			case "ignored-removal":
				device.ignoreRemoval = true
				wantRemoval = 1
			case "failed-sync":
				device.fail = true
				wantRemoval = 1
			case "read-only":
				if a.UserAccessMatches(next, ids) || device.removals != 0 || len(device.table) != 2 {
					t.Fatal("read-only operation touched peers")
				}
				return
			}
			preserved := device.table[testWGPubKeyB]
			err := a.SetUserAccess(next, ids, false)
			if err == nil || device.removals != wantRemoval || device.table[testWGPubKeyB] != preserved {
				t.Fatal("wrong refusal or peer selection")
			}
			_, stillLive := device.table[testWGPubKeyA]
			if stillLive != (wantRemoval == 0 || device.ignoreRemoval) {
				t.Fatal("wrong old peer state")
			}
			if mode == "ignored-removal" && !strings.Contains(err.Error(), "retirement unconfirmed") {
				t.Fatal("silent failure of retirement")
			}
		})
	}
}

func TestFailedAWGSubnetChangeKeepsServingBinding(t *testing.T) {
	a, _ := twoInterfaceAdapter(t)
	if err := a.ApplyInbound(51820, inboundJSON(t, "first", 1, nil)); err != nil {
		t.Fatal(err)
	}
	u := core.User{UserID: "fixture", AmneziaWGPublicKey: testWGPubKeyA, AmneziaWGAllowedIP: "10.66.66.2"}
	if err := a.AddUserOn(u, []string{"first"}); err != nil {
		t.Fatal(err)
	}
	req := strings.ReplaceAll(string(inboundJSON(t, "replacement", 1, nil)), "10.66.66.0", "10.77.77.0")
	if err := a.ApplyInbound(51820, []byte(req)); err == nil {
		t.Fatal("changed subnet with a live peer")
	}
	if a.inboundID != "first" || a.inboundUnconfirmed {
		t.Fatal("refused input displaced the working binding")
	}
}
