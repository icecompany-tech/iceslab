package awgports

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Isolated lab only. Pin the complete prepared kernel representation,
// excluding only traffic counters, permit contents and lifecycle chains.
func labDNATState(ctx context.Context, p ExitObservation, id uuid.UUID) (dnatState, error) {
	table := dnatTable(p)
	cmd := exec.CommandContext(ctx, "/usr/sbin/nft", "-j", "-a", "-n", "list", "table", "ip", table)
	cmd.Env = []string{"TZ=UTC", "LC_ALL=C"}
	body, err := cmd.Output()
	if err != nil {
		return dnatState{}, err
	}
	return parseDNATState(body, p, id, false)
}

// NFT_MSG_GETGEN. This lab socket can only query the isolated router.
func labDNATGeneration(ctx context.Context) (uint32, error) { return readDNATGeneration(ctx) }

func checkDNATRecovery(t *testing.T, ns uint64, index func(string) int, phase func(string)) {
	ctx := t.Context()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal("executable")
	}
	dir := filepath.Join(filepath.Dir(bin), "checkpoint")
	role := os.Getenv("ICESLAB_DNAT_ROLE")
	emit := func(label, b string) { fmt.Println(label, base64.StdEncoding.EncodeToString([]byte(b))) }
	handover := os.Getenv("ICESLAB_DNAT_MODE") == "handover"
	restart := handover || os.Getenv("ICESLAB_DNAT_MODE") == "restart"
	var authority dnatScope
	var supplied ExitObservation
	fromPanel := handover && os.Getenv("ICESLAB_E4_PORT_BRIDGE") != ""
	if handover && !fromPanel && role == "arm-order" {
		checkActivationOrdering(t, ns, index)
		return
	}
	if fromPanel {
		authority, supplied = panelObservation(t, ns, index)
	} else {
		authority = labAuthority(t, ns)
	}
	if handover && role != "successor" {
		dir = filepath.Join(filepath.Dir(bin), "agent", authority.Installation.String())
	}
	if restart {
		switch role {
		case "drain", "drain-stale", "drain-fresh", "readback", "conflict", "fabricated":
			if !handover {
				t.Fatal("handover only")
			}
			digest := labReadPin(t, controllerConn(t))
			labCleanDNAT(t, dir, role, dnatAnchor{Scope: authority, Intent: digest}, phase)
			return
		case "pin", "nextpin", "refuse", "lookup", "missing", "stale":
			labController(t, bin, role, authority, phase)
			return
		case "untrusted":
			if labReadPin(t, controllerConn(t)) != [32]byte{} {
				t.Fatal("untrusted controller")
			}
			fmt.Println("REFUSED")
			return
		}
	}
	switch role {
	case "restore", "confirm", "foreign":
		var digest [32]byte
		if restart {
			digest = labReadPin(t, controllerConn(t))
			if digest == [32]byte{} {
				t.Fatal("missing controller proof")
			}
		} else {
			decoded, err := hex.DecodeString(os.Getenv("ICESLAB_DNAT_EXPECTED"))
			if err != nil || len(decoded) != 32 {
				t.Fatal("expected identity")
			}
			digest = [32]byte(decoded)
		}
		calls := 0
		err = recoverDNAT(ctx, dir, dnatAnchor{Scope: authority, Intent: digest}, labDNATState, labDNATGeneration, func(ctx context.Context, gen uint32, change dnatChange) error {
			calls++
			if role != "restore" || calls != 1 {
				t.Fatal("unexpected kernel write")
			}
			if fromPanel {
				checkKernelRetirement(t, ctx, gen, change)
				fmt.Println("CLOSED", gen)
			} else {
				var b strings.Builder
				for _, row := range change.rows {
					b.WriteString(withdrawDNAT(row.Proof, row.Instance))
				}
				emit(fmt.Sprint("CLOSE ", gen), b.String())
			}
			phase("applied")
			return nil
		})
		if fromPanel && role == "restore" {
			if err != nil || calls != 1 {
				t.Fatal("close confirmation")
			}
			again := dnatAnchor{Scope: authority, Intent: digest}
			err = recoverDNAT(ctx, dir, again, labDNATState, labDNATGeneration, func(context.Context, uint32, dnatChange) error {
				t.Fatal("second close write")
				return ErrPortCheckUncertain
			})
			if err != nil {
				t.Fatal("close replay")
			}
			fmt.Println("CLOSE-VERIFIED")
			return
		}
		if role == "foreign" {
			if err == nil || calls != 0 {
				t.Fatal("replacement accepted")
			}
			fmt.Println("REFUSED")
			return
		}
		if err != nil || role != "confirm" || calls != 0 {
			t.Fatal("unverified recovery")
		}
		fmt.Println("CONFIRMED")
		return
	case "a", "b", "spoof", "rejected", "successor":
	default:
		t.Fatal("unknown owner")
	}
	owner := 0
	if role == "b" || role == "successor" {
		owner = 1
		dir += "B"
	} else if role == "spoof" {
		dir += "S"
	} else if role == "rejected" {
		dir += "R"
	}
	if os.Mkdir(dir, 0700) != nil {
		t.Fatal("private directory")
	}
	l, err := lockDNAT(dir)
	if err != nil {
		t.Fatal("intent lock")
	}
	defer l.Close()
	node, gen := uuid.New(), uuid.New()
	installation := uuid.New()
	owned := role == "a" || role == "rejected" || role == "successor"
	paired := restart && owned
	if owned {
		node, gen, installation = authority.Node, authority.Generation, authority.Installation
	}
	now := time.Now().UTC()
	var claims []*PortClaim
	protocols := []string{"tcp", "udp"}
	if fromPanel {
		protocols = []string{supplied.Reservation.Transport}
	}
	for _, proto := range protocols {
		p := preparePortFixture(ns, now)
		p.NodeID, p.Generation = node, gen
		if owned {
			p.Reservation.Ref = authority.Reservations[len(claims)]
		}
		p.RouteUntil = now.Add(44 * time.Second)
		if handover && role == "a" && !fromPanel {
			fields := strings.Split(os.Getenv("ICESLAB_DNAT_INPUTS"), ",")
			if len(fields) != 9 {
				t.Fatal("mapping fixture")
			}
			deadline, e := strconv.ParseInt(fields[8], 10, 64)
			if e != nil {
				t.Fatal("mapping deadline")
			}
			p.RouteUntil = time.Unix(deadline, 0).UTC()
			for j, dst := range []*uuid.UUID{&p.Reservation.DeviceID, &p.Reservation.LeaseID, &p.LinkID, &p.AttemptID} {
				id, e := uuid.Parse(fields[4*len(claims)+j])
				if e != nil || id == uuid.Nil {
					t.Fatal("mapping ID")
				}
				*dst = id
			}
		}
		p.UplinkName = "br0"
		p.Uplink = index("br0")
		p.TunnelIndex = index([]string{"rsa0", "rsb0"}[owner])
		p.SNAT = netip.MustParseAddr([]string{"198.51.100.11", "198.51.100.12"}[owner])
		if role == "successor" {
			p.SNAT = netip.MustParseAddr("198.51.100.11")
		}
		p.Reservation.LocalIP = p.SNAT
		p.Reservation.PeerIP = netip.MustParseAddr([]string{"10.77.0.2", "10.77.0.6"}[owner])
		p.PeerSelector = netip.PrefixFrom(p.Reservation.PeerIP, 32)
		p.Reservation.Transport = proto
		p.Reservation.First, p.Reservation.Last, p.Reservation.PeerFirst = 24011, 24012-uint16(owner), 31011+1000*uint16(owner)
		if role == "successor" {
			p.Reservation.Last = 24012
		}
		if fromPanel {
			p = supplied
		}
		c, err := ClaimAWGPort(ctx, p.Reservation.Ref, func(context.Context, ReservationRef) (ExitObservation, error) { return p, nil })
		if err != nil {
			t.Fatal("claim failed")
		}
		defer c.Close()
		claims = append(claims, c)
	}
	prepared, rejected := false, false
	pin := func(anchor dnatAnchor) error {
		if !paired {
			return nil
		}
		conn := controllerConn(t)
		if json.NewEncoder(conn).Encode(anchor) != nil {
			t.Fatal("submission")
		}
		reply := labReadPin(t, conn)
		rejected = reply == [32]byte{}
		if reply != anchor.Intent {
			return ErrPortCheckUncertain
		}
		return nil
	}
	if fromPanel {
		if !paired || len(claims) != 1 {
			t.Fatal("single panel dispatch required")
		}
		src, e := OpenReceiptSource(filepath.Dir(bin), node, gen, os.Getenv("ICESLAB_DNAT_NFT_SHA256"))
		if e != nil {
			t.Fatal("installer authority")
		}
		install := dnatInstaller{authority: src}
		handoff := func(a dnatAnchor) error {
			fmt.Println("PREPARED", dnatTable(supplied))
			phase("prepared")
			prepared = true
			return pin(a)
		}
		err = install.install(ctx, l, authority, claims[0], handoff)
		if os.Getenv("ICESLAB_DNAT_PROTO") == "race" {
			if !prepared || !rejected || err == nil || claims[0].state.Load() != claimStaged {
				t.Fatal("activation on refused pin")
			}
			fmt.Println("REFUSED")
			return
		}
		if err != nil || rejected || !prepared {
			t.Fatal("local activation", err)
		}
		if install.install(ctx, l, authority, claims[0], func(dnatAnchor) error { t.Fatal("repeated pin"); return nil }) == nil {
			t.Fatal("repeated activation")
		}
		fmt.Println("ARMED")
		phase("exit")
		t.Fatal("missing crash")
	}
	sum, genID, rows, err := l.prepareGrants(ctx, claims, labDNATState, labDNATGeneration, func(ctx context.Context, b string) error {
		emit("PREPARE", b)
		phase("prepared")
		prepared = true
		return nil
	}, installation, pin)
	var arms []string
	if err == nil {
		if len(rows) != len(claims) {
			t.Fatal("invalid prepared intent")
		}
		for _, c := range claims {
			arm, e := c.armDNAT(ctx)
			if e != nil {
				t.Fatal("lab arm")
			}
			arms = append(arms, arm)
		}
	}
	if role == "rejected" {
		if !prepared || !rejected || err == nil || len(arms) != 0 {
			t.Fatal("activation on refused pin")
		}
		fmt.Println("REFUSED")
		return
	}
	if role == "spoof" {
		if !prepared || err == nil || len(arms) != 0 {
			t.Fatal("changed preparation accepted")
		}
		if _, e := os.Lstat(filepath.Join(dir, "intent")); !os.IsNotExist(e) {
			t.Fatal("untrusted intent persisted")
		}
		fmt.Println("REFUSED")
		return
	}
	if err != nil {
		t.Fatal("intent and activation", err)
	}
	if paired {
		fmt.Printf("PINNED %d\n", genID)
	} else {
		fmt.Printf("INTENT %x %d\n", sum, genID)
	}
	for _, arm := range arms {
		emit("ARM", arm)
	}
	phase("exit")
	if role != "b" && role != "successor" {
		t.Fatal("missing crash")
	}
	for _, c := range claims {
		c.retire()
		b, err := c.closeDNAT()
		if err != nil {
			t.Fatal("neighbor closure")
		}
		emit("CLOSE", b)
	}
	phase("closed")
	for _, c := range claims {
		if _, err := labClosedDNAT(ctx, dnatTable(c.proof), c.instance); err != nil {
			t.Fatal("neighbor close verification")
		}
	}
}
