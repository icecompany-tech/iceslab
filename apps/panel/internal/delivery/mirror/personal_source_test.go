package mirror_test

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

func TestPersonalSourceSubscriptionOnlyAfterExactProof(t *testing.T) {
	for _, name := range []string{"confirmed", "deadline", "legacy", "denied membership", "foreign user", "no squad grant", "conflicting lease", "wrong node", "wrong profile", "trojan", "missing credentials",
		"reissued", "reissued reversed order", "reissued no ACK", "revoked with ordinary grant", "revoked with squad grant",
		"reissued denied membership", "reissued user deny", "reissued wrong subject", "reissued same lease",
		"reissued wrong product", "reissued no squad grant", "reissued duplicate ACK", "reissued another active binding", "reissued two products on node"} {
		t.Run(name, func(t *testing.T) {
			s := directFixture()
			s.BuiltAt = at
			user, group, adjacent := uuid.New(), uuid.New(), uuid.New()
			s.Users[0].ID = user.String()
			s.Users[0].SquadIDs = []string{group.String(), adjacent.String()}
			b := productaccess.Binding{ProductID: uuid.New(), BindingID: uuid.New(), NodeID: uuid.New(), ProfileID: uuid.New(), Active: true, Version: 2}
			a := productaccess.Assignment{ID: uuid.New(), ProductID: b.ProductID, UserID: user, Version: 3, LeaseID: uuid.New(), LeaseVersion: 4, PersonalBindingID: b.BindingID, PersonalUntil: at.Add(time.Second).UnixMilli()}
			h := &s.DirectHosts[0]
			h.ID, h.BindingID, h.NodeID, h.ProfileID = uuid.NewString(), b.BindingID.String(), b.NodeID.String(), b.ProfileID.String()
			s.Squads = []contract.SquadRecord{
				{ID: group.String(), HostGrant: &contract.SquadHostGrant{ProfileIDs: []string{h.ProfileID}, HostIDs: []string{h.ID}}},
				{ID: adjacent.String(), HostGrant: &contract.SquadHostGrant{ProfileIDs: []string{uuid.NewString()}}},
			}
			extra := productaccess.Assignment{ID: uuid.New(), ProductID: b.ProductID, SquadID: group, Version: 1}
			rows := []productaccess.Assignment{a}
			old := productaccess.Assignment{ID: uuid.New(), ProductID: b.ProductID, UserID: user, Version: 2, LeaseID: uuid.New(), LeaseVersion: 1, Revoked: true}
			bindings := []productaccess.Binding{b}
			if strings.HasPrefix(name, "reissued") {
				rows = append(rows, old, extra)
			}
			when := at
			switch name {
			case "reissued reversed order":
				rows = []productaccess.Assignment{old, a}
			case "reissued no ACK":
				rows[0].PersonalBindingID, rows[0].PersonalUntil = uuid.Nil, 0
			case "revoked with ordinary grant":
				extra.SquadID, extra.UserID = uuid.Nil, user
				rows = []productaccess.Assignment{old, extra}
			case "revoked with squad grant":
				rows = []productaccess.Assignment{old, extra}
			case "reissued denied membership":
				rows[2].Denied, rows[2].SquadID = true, adjacent
			case "reissued user deny":
				rows[2].Denied, rows[2].SquadID, rows[2].UserID = true, uuid.Nil, user
			case "reissued wrong subject":
				rows[0].UserID = uuid.New()
			case "reissued same lease":
				rows[0].LeaseID = old.LeaseID
			case "reissued wrong product":
				other := b
				other.ProductID, other.BindingID = uuid.New(), uuid.New()
				bindings = append(bindings, other)
				rows[0].ProductID, rows[0].PersonalBindingID = other.ProductID, other.BindingID
			case "reissued no squad grant":
				s.Users[0].SquadIDs = []string{adjacent.String()}
			case "reissued duplicate ACK":
				other := a
				other.ID, other.LeaseID = uuid.New(), uuid.New()
				rows = append(rows, other)
			case "reissued another active binding":
				other := b
				other.BindingID = uuid.New()
				bindings = append(bindings, other)
			case "reissued two products on node":
				other, duplicate := b, a
				other.ProductID, other.BindingID = uuid.New(), uuid.New()
				duplicate.ProductID, duplicate.PersonalBindingID = other.ProductID, other.BindingID
				duplicate.ID, duplicate.LeaseID = uuid.New(), uuid.New()
				bindings = append(bindings, other)
				rows = append(rows, duplicate)
			case "deadline":
				when = time.UnixMilli(a.PersonalUntil)
				rows = append(rows, extra)
			case "legacy":
				rows[0].PersonalBindingID, rows[0].PersonalUntil = uuid.Nil, 0
				rows = append(rows, extra)
			case "denied membership":
				extra.Denied, extra.SquadID = true, adjacent
				rows = append(rows, extra)
			case "foreign user":
				s.Users[0].ID = uuid.NewString()
			case "no squad grant":
				s.Users[0].SquadIDs = []string{adjacent.String()}
			case "conflicting lease":
				extra.LeaseID, extra.LeaseVersion = uuid.New(), 1
				rows = append(rows, extra)
			case "wrong node":
				h.NodeID = uuid.NewString()
			case "wrong profile":
				bindings[0].ProfileID = uuid.New()
			case "trojan":
				h.Kind = "trojan"
			case "missing credentials":
				s.Users[0].Credentials.XrayUUID = ""
			}
			s.ProductAccess = &productaccess.Policy{Bindings: bindings, Assignments: rows}
			fp, err := snapshot.Fingerprint(s)
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := snapshot.Encode(s)
			if err != nil {
				t.Fatal(err)
			}
			read, err := snapshot.DecodeTagged(bytes.NewReader(encoded), fp)
			if err != nil {
				t.Fatal(err)
			}
			m := mirror.New(kernel.FixedClock(at))
			if err := m.Apply(fp, read, nil); err != nil {
				t.Fatal(err)
			}
			prepared, err := m.Prepare(testToken, mirror.ClientRequest{Format: "raw"})
			if err != nil {
				t.Fatal(err)
			}
			body, err := prepared.Render(when)
			if err != nil {
				t.Fatal(err)
			}
			if name == "confirmed" || name == "reissued" || name == "reissued reversed order" {
				if body != wantRaw {
					t.Fatal("subscription changed the VLESS endpoint or leaked private evidence")
				}
				expired, err := prepared.Render(time.UnixMilli(a.PersonalUntil))
				if err != nil || expired != "" {
					t.Fatal("a prepared subscription survived its personal deadline")
				}
				return
			}
			if strings.TrimSpace(body) != "" {
				t.Fatal("unexpected personal route")
			}
		})
	}
}
