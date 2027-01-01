package awgports

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Only used in the isolated fixture. Never install host rules via this reader.
func labClosedDNAT(ctx context.Context, table string, id uuid.UUID) (closedDNAT, error) {
	cmd := exec.CommandContext(ctx, "/usr/sbin/nft", "-j", "-a", "-n", "list", "table", "ip", table)
	cmd.Env = []string{"TZ=UTC", "LC_ALL=C"}
	body, err := cmd.Output()
	if err != nil {
		return closedDNAT{}, err
	}
	type object struct {
		Name, Table, Family, Hook string
		Handle                    uint64
		Elem                      []json.RawMessage
	}
	var out struct {
		Nftables []struct{ Table, Set, Chain, Rule *object }
	}
	if err = json.Unmarshal(body, &out); err != nil {
		return closedDNAT{}, err
	}
	got := closedDNAT{instance: id}
	need := map[string]string{"publish": "prerouting", "local_guard": "input", "forwarded": "forward", "translated": "postrouting", "activated": "", fmt.Sprintf("withdrawn_%x", id[:]): ""}
	for _, row := range out.Nftables {
		if x := row.Chain; x != nil && (x.Name == "drained" || strings.HasPrefix(x.Name, "drained_")) {
			if got.drained {
				return closedDNAT{}, ErrPortCheckUncertain
			}
			if x.Name != "drained" {
				parsed, e := uuid.Parse(strings.TrimPrefix(x.Name, "drained_"))
				if e != nil || parsed == uuid.Nil || fmt.Sprintf("drained_%x", parsed[:]) != x.Name {
					return closedDNAT{}, ErrPortCheckUncertain
				}
				got.attempt = parsed
			}
			got.drained = true
			need = map[string]string{x.Name: "", "activated": ""}
		}
	}
	for _, row := range out.Nftables {
		if got.drained && row.Rule != nil {
			return closedDNAT{}, ErrPortCheckUncertain
		}
		if x := row.Table; x != nil && x.Name == table && x.Family == "ip" {
			got.table = x.Handle
		}
		if x := row.Set; x != nil && x.Name == permitSet(id) && x.Family == "ip" && x.Table == table && len(x.Elem) == 0 {
			got.gate = x.Handle
		}
		if x := row.Chain; x != nil {
			hook, ok := need[x.Name]
			if !ok || x.Table != table || x.Family != "ip" || hook != x.Hook {
				return closedDNAT{}, ErrPortCheckUncertain
			}
			delete(need, x.Name)
		}
	}
	if got.table == 0 || got.gate == 0 || len(need) != 0 {
		return closedDNAT{}, ErrPortCheckUncertain
	}
	return got, nil
}

func checkDNATReuse(t *testing.T, ns uint64, index func(string) int, phase func(string)) {
	t.Helper()
	encode := func(s string, err error) string {
		if err != nil || s == "" {
			t.Fatal("missing transaction")
		}
		return base64.StdEncoding.EncodeToString([]byte(s))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	for owner := range 2 {
		var claims []*PortClaim
		for _, proto := range []string{"tcp", "udp"} {
			p := preparePortFixture(ns, time.Now().UTC())
			p.RouteUntil = time.Now().UTC().Add(48 * time.Second)
			p.UplinkName = "br0"
			p.Uplink = index(p.UplinkName)
			p.TunnelIndex = index([]string{"rsa0", "rsb0"}[owner])
			p.SNAT = netip.MustParseAddr("198.51.100.11")
			p.Reservation.LocalIP = p.SNAT
			p.Reservation.PeerIP = netip.MustParseAddr([]string{"10.77.0.2", "10.77.0.6"}[owner])
			p.PeerSelector = netip.PrefixFrom(p.Reservation.PeerIP, 32)
			p.Reservation.Transport = proto
			p.Reservation.First, p.Reservation.Last, p.Reservation.PeerFirst = 24011, 24012, 31011+uint16(owner)*1000
			c, err := ClaimAWGPort(ctx, p.Reservation.Ref, func(context.Context, ReservationRef) (ExitObservation, error) { return p, nil })
			if err != nil {
				t.Fatal("reuse claim", err)
			}
			defer c.Close()
			claims = append(claims, c)
			fmt.Println("PLAN", dnatTable(p), encode(c.dnat(ctx)))
		}
		phase("prepared")
		for _, c := range claims {
			fmt.Println("ARM", encode(c.armDNAT(ctx)))
		}
		phase("withdraw")
		for _, c := range claims {
			c.retire()
			if _, err := labClosedDNAT(ctx, dnatTable(c.proof), c.instance); err == nil {
				t.Fatal("active permit appeared closed")
			}
			fmt.Println("CLOSE", encode(c.closeDNAT()))
		}
		phase("closed")
		var closed []closedDNAT
		for _, c := range claims {
			stamp, err := labClosedDNAT(ctx, dnatTable(c.proof), c.instance)
			if err != nil {
				t.Fatal("unconfirmed closure")
			}
			closed = append(closed, stamp)
			if batch, err := c.drainDNAT(ctx, stamp, labClosedDNAT); batch != "" || (!errors.Is(err, ErrPortConflict) && !errors.Is(err, ErrPortCheckUncertain)) {
				t.Fatal("early hook removal")
			}
			if other, err := ClaimAWGPort(ctx, c.proof.Reservation.Ref, c.observe); other != nil || !errors.Is(err, ErrPortConflict) {
				t.Fatal("early reuse")
			}
		}
		fmt.Println("RETAINED")
		phase("drained")
		for i, c := range claims {
			stamp := closed[i]
			if c.confirmDNATDrain(ctx, stamp, labClosedDNAT) == nil {
				t.Fatal("absent removal confirmed")
			}
			wrong := stamp
			wrong.gate++
			if b, err := c.drainDNAT(ctx, wrong, labClosedDNAT); b != "" || err == nil {
				t.Fatal("stale permit handle")
			}
			fmt.Println("DRAIN", encode(c.drainDNAT(ctx, stamp, labClosedDNAT)))
		}
		phase("removed")
		for i, c := range claims {
			wrong := closed[i]
			wrong.table++
			if c.confirmDNATDrain(ctx, wrong, labClosedDNAT) == nil {
				t.Fatal("foreign closure accepted")
			}
			if c.confirmDNATDrain(ctx, closed[i], labClosedDNAT) != nil {
				t.Fatal("unconfirmed post-drain")
			}
			if b, err := c.drainDNAT(ctx, closed[i], labClosedDNAT); err == nil || b != "" {
				t.Fatal("removed hooks accepted")
			}
		}
		for _, c := range claims {
			if c.Close() != nil {
				t.Fatal("close failed")
			}
		}
	}
}
