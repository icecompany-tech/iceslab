package snapshot

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

func TestPersonalSourceWireStaysPrivateForOlderReaders(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	b := productaccess.Binding{ProductID: uuid.New(), BindingID: uuid.New(), NodeID: uuid.New(), ProfileID: uuid.New(), Active: true, Version: 3}
	a := productaccess.Assignment{ID: uuid.New(), UserID: uuid.New(), ProductID: b.ProductID, Version: 1, LeaseID: uuid.New(), LeaseVersion: 2, ExpiresAt: now.Add(time.Minute)}
	p := &productaccess.Policy{Bindings: []productaccess.Binding{b}, Assignments: []productaccess.Assignment{a}}
	s := Snapshot{ProductAccess: p, BuiltAt: now}
	legacy, err := Lines(s)
	if err != nil || bytes.Contains(legacy, []byte("Personal")) {
		t.Fatal("unexpected proof fields in unconfirmed snapshot")
	}
	a.PersonalBindingID, a.PersonalUntil = b.BindingID, now.Add(time.Second).UnixMilli()
	p.Assignments[0] = a
	buf, err := Lines(s)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeLines(bytes.NewReader(buf))
	if err != nil || got.ProductAccess.Assignments[0] != a {
		t.Fatal("lost proof or underlying lease")
	}
	group := []uuid.UUID{uuid.New()}
	if got.ProductAccess.AllowedFor(a.UserID, b.BindingID, b.NodeID, b.ProfileID, group, group, now) {
		t.Fatal("ordinary access bypassed the lease")
	}
	// Old readers ignore the two additions. Decode exactly that view and
	// ensure a competing grant cannot turn the retained lease into access.
	old, err := DecodeLines(bytes.NewReader(legacy))
	if err != nil {
		t.Fatal(err)
	}
	old.ProductAccess.Assignments = append(old.ProductAccess.Assignments, productaccess.Assignment{ID: uuid.New(), ProductID: b.ProductID, SquadID: group[0], Version: 1})
	if old.ProductAccess.AllowedFor(a.UserID, b.BindingID, b.NodeID, b.ProfileID, group, group, now) {
		t.Fatal("reader without proof exposed a leased route")
	}

	for _, mutate := range []func(*productaccess.Assignment){
		func(r *productaccess.Assignment) { r.PersonalUntil = 0 },
		func(r *productaccess.Assignment) { r.PersonalUntil = r.ExpiresAt.UnixMilli() + 1 },
		func(r *productaccess.Assignment) { r.PersonalBindingID = uuid.Nil },
		func(r *productaccess.Assignment) { r.PersonalBindingID = uuid.New() },
		func(r *productaccess.Assignment) { r.ProductID = uuid.New() },
		func(r *productaccess.Assignment) { r.LeaseID, r.LeaseVersion = uuid.Nil, 0 },
		func(r *productaccess.Assignment) { r.Denied = true },
		func(r *productaccess.Assignment) { r.Revoked = true },
		func(r *productaccess.Assignment) { r.UserID, r.SquadID = uuid.Nil, uuid.New() },
	} {
		p.Assignments[0] = a
		mutate(&p.Assignments[0])
		if _, err := Lines(s); !errors.Is(err, ErrBroken) {
			t.Fatal("published an invalid personal assignment")
		}
	}
	for _, key := range []string{"PersonalUntil", "PersonalBindingID", "LeaseID", "LeaseVersion"} {
		for _, remove := range []bool{false, true} {
			raw, err := json.Marshal(a)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			if remove {
				delete(fields, key)
			} else {
				fields[key] = json.RawMessage("null")
			}
			line, err := json.Marshal(map[string]any{"assignment": fields})
			if err != nil {
				t.Fatal(err)
			}
			n := 1
			r := productAccessReader{expected: productAccessCatalog{Assignments: &n}}
			if err := r.read("productAssignment", line); !errors.Is(err, ErrBroken) {
				t.Errorf("accepted missing/null %s", key)
			}
		}
	}
}
