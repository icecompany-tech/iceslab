package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func personalCommandFixture() (productaccess.Assignment, productaccess.Binding) {
	grant := productaccess.Assignment{
		ID: uuid.New(), UserID: uuid.New(), ProductID: uuid.New(), Version: 3, LeaseID: uuid.New(), LeaseVersion: 7,
	}
	binding := productaccess.Binding{
		ProductID: grant.ProductID, BindingID: uuid.New(), NodeID: uuid.New(), ProfileID: uuid.New(), Active: true, Version: 5,
	}
	return grant, binding
}

func TestUniquePersonalBinding(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	grant, binding := personalCommandFixture()
	other, second := personalCommandFixture()
	second.NodeID, other.UserID = binding.NodeID, grant.UserID
	for _, tc := range []struct {
		name   string
		change func(*productaccess.Policy)
		want   bool
	}{
		{"second grant same node", func(*productaccess.Policy) {}, false},
		{"revoked lease reused", func(p *productaccess.Policy) {
			p.Assignments[1].LeaseID = grant.LeaseID
			p.Assignments[1].Revoked = true
		}, false},
		{"revoked lease replaced", func(p *productaccess.Policy) { p.Assignments[1].Revoked = true }, true},
		{"other user in same personal slot", func(p *productaccess.Policy) { p.Assignments[1].UserID = uuid.New() }, false},
		{"other user ordinary scope", func(p *productaccess.Policy) {
			p.Assignments[1].UserID = uuid.New()
			p.Assignments[1].LeaseID = uuid.Nil
			p.Assignments[1].LeaseVersion = 0
		}, true},
		{"other node", func(p *productaccess.Policy) { p.Bindings[1].NodeID = uuid.New() }, true},
		{"second binding for product on another node", func(p *productaccess.Policy) {
			p.Bindings[1].NodeID = uuid.New()
			p.Bindings[1].ProductID = grant.ProductID
		}, false},
		{"inactive second binding", func(p *productaccess.Policy) { p.Bindings[1].Active = false }, true},
		{"expired second grant", func(p *productaccess.Policy) { p.Assignments[1].ExpiresAt = now }, true},
		{"revoked second grant", func(p *productaccess.Policy) { p.Assignments[1].Revoked = true }, true},
		{"ordinary grant", func(p *productaccess.Policy) { p.Assignments[1].LeaseID = uuid.Nil; p.Assignments[1].LeaseVersion = 0 }, true},
		{"foreign owner", func(p *productaccess.Policy) { p.Assignments = p.Assignments[:1]; p.Assignments[0].UserID = uuid.New() }, false},
		{"changed lease", func(p *productaccess.Policy) { p.Assignments = p.Assignments[:1]; p.Assignments[0].LeaseVersion++ }, false},
		{"inactive selected binding", func(p *productaccess.Policy) { p.Bindings[0].Active = false }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := productaccess.Policy{Bindings: []productaccess.Binding{binding, second}, Assignments: []productaccess.Assignment{grant, other}}
			tc.change(&p)
			selected, ok := sourceBinding(&p, grant, binding.BindingID, binding.NodeID, now, false)
			if ok != tc.want || (ok && selected != binding) {
				t.Fatal("unexpected binding decision")
			}
		})
	}
}

func TestPersonalCommandBoundsAndReceipt(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	grant, binding := personalCommandFixture()
	identity, addressID := uuid.New(), uuid.New()
	const local = "10.77.0.11"
	for _, tc := range []struct {
		name                     string
		lease, access, age, want time.Duration
	}{
		{"unlimited user capped", 5 * time.Minute, 0, 0, 90 * time.Second},
		{"lease", 50 * time.Second, time.Minute, 0, 50 * time.Second},
		{"earlier user or grant", time.Minute, time.Second + time.Microsecond, 0, time.Second},
		{"inventory", 5 * time.Minute, time.Minute, addressinventory.MaxAge - time.Second, time.Second},
		{"inventory expired", time.Minute, 0, addressinventory.MaxAge, 0},
		{"future observation", time.Minute, 0, -time.Second, 0},
		{"sub millisecond remaining", time.Minute, time.Microsecond, 0, 0},
		{"expired lease", 0, time.Minute, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := grant
			if tc.access != 0 {
				a.ExpiresAt = now.Add(tc.access)
			}
			src := exitrights.PersonalSource{AddressID: addressID.String(), LocalIP: local, PublicIP: "1.1.1.1", ExpiresAt: now.Add(tc.lease)}
			cmd, receipt, err := personalCommandFor(a, binding, src, identity, 29, now.Add(-tc.age).Format(time.RFC3339Nano), now)
			if tc.want == 0 {
				if !errors.Is(err, subscribers.ErrPersonalSourceDenied) || cmd != (wire.PersonalSourceCommand{}) || receipt != (productaccess.PersonalReceipt{}) {
					t.Fatal("refused material escaped")
				}
				return
			}
			expiry := now.Add(tc.want).UnixMilli()
			if err != nil || cmd.Validate(now) != nil || cmd.UserID != grant.UserID.String() || cmd.BindingID != binding.BindingID.String() ||
				cmd.LeaseID != grant.LeaseID.String() || cmd.LeaseVersion != grant.LeaseVersion || cmd.Revision != 29 ||
				cmd.XrayUUID != identity.String() || cmd.LocalIP != local || cmd.ExpiresAt != expiry {
				t.Fatal("command identity or expiry mismatch")
			}
			if receipt != (productaccess.PersonalReceipt{
				AssignmentID: grant.ID, BindingID: binding.BindingID, UserID: grant.UserID, NodeID: binding.NodeID, LeaseID: grant.LeaseID,
				XrayUUID: identity, AddressID: addressID, AssignmentVersion: grant.Version, BindingVersion: binding.Version,
				LeaseVersion: grant.LeaseVersion, Revision: 29, ExpiresAt: expiry,
			}) {
				t.Fatal("receipt mismatch")
			}
		})
	}
}

// Provide the sqlc read row without a database or a network listener.
type personalInventoryRow struct {
	pgx.Tx
	raw                []byte
	baseline, expected string
	failed             bool
}

func (r personalInventoryRow) QueryRow(context.Context, string, ...any) pgx.Row { return r }
func (r personalInventoryRow) Scan(out ...any) error {
	*out[0].(*bool) = true
	*out[2].(*bool) = r.failed
	*out[4].(*[]byte) = r.raw
	*out[5].(*string) = r.baseline
	*out[6].(*string) = r.expected
	return nil
}

func TestPersonalVerifiedSnapshot(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	node := uuid.New()
	id := exitrights.StableAddressID(node, "eth0", "10.77.0.11").String()
	snapshot := wire.AddressSnapshot{
		Schema: 1, NodeID: node.String(), Generation: uuid.NewString(), Revision: "3", ObservedAt: now.Format(time.RFC3339Nano),
		Routes: []wire.AddressRoute{}, Addresses: []wire.AddressObservation{{
			ID: id, Interface: "eth0", Kind: "host", Up: true, LocalIP: "10.77.0.11", PrefixLength: 24,
			Observations: []wire.AddressProbe{{Observer: "a", Status: "ok", PublicIP: "1.1.1.1"}, {Observer: "b", Status: "ok", PublicIP: "1.1.1.1"}},
		}},
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	current, changed := "{\""+id+"\":\"1.1.1.1\"}", "{\""+id+"\":\"8.8.8.8\"}"
	for _, tc := range []struct {
		name, baseline, expected string
		failed                   bool
		at                       time.Time
		want                     bool
	}{
		{"first confirmed", current, "{}", false, now, true},
		{"changed baseline", changed, "{}", false, now, false},
		{"operator mismatch", current, changed, false, now, false},
		{"operator override", changed, current, false, now, true},
		{"failed poll", current, "{}", true, now, false},
		{"stale", current, "{}", false, now.Add(addressinventory.MaxAge), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := personalInventoryRow{raw: raw, baseline: tc.baseline, expected: tc.expected, failed: tc.failed}
			got, err := addressinventory.New(row).VerifiedSnapshot(t.Context(), node, tc.at)
			if tc.want {
				if err != nil || got.Generation != snapshot.Generation || len(got.Addresses) != 1 || got.Addresses[0].ID != id {
					t.Fatal("wrong verified snapshot")
				}
			} else if !errors.Is(personalXrayError(err), subscribers.ErrPersonalSourceDenied) || got.NodeID != "" {
				t.Fatal("stale or conflicting inventory escaped")
			}
		})
	}
	if err := personalXrayError(errors.New("secret SQL details")); errors.Is(err, subscribers.ErrPersonalSourceDenied) || strings.Contains(err.Error(), "secret") {
		t.Fatal("database failure misclassified or leaked")
	}
}

func TestResolvePersonalCommandRefusesBeforeGrant(t *testing.T) {
	grant, binding := personalCommandFixture()
	now := time.Unix(1800000000, 0).UTC()
	for _, tc := range []struct {
		name     string
		tx       pgx.Tx
		revision int64
		at       time.Time
	}{
		{"missing transaction", nil, 1, now},
		{"invalid revision", personalInventoryRow{}, 0, now},
		{"zero time", personalInventoryRow{}, 1, time.Time{}},
		{"missing inventory", personalInventoryRow{}, 1, now},
		{"failed inventory", personalInventoryRow{raw: []byte("{}"), failed: true}, 1, now},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd, receipt, err := resolvePersonalCommand(t.Context(), tc.tx, grant.UserID, binding.BindingID, binding.NodeID, tc.revision, tc.at)
			if !errors.Is(err, subscribers.ErrPersonalSourceDenied) || cmd != (wire.PersonalSourceCommand{}) || receipt != (productaccess.PersonalReceipt{}) {
				t.Fatal("personal access refusal exposed a command or receipt")
			}
		})
	}
}
