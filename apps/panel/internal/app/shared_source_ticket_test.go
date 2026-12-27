package app

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

func TestSharedSourceTicketIdentity(t *testing.T) {
	a, b := personalCommandFixture()
	p := exitrights.SharedProof{SquadID: uuid.New(), Revision: 9, Source: exitrights.PersonalSource{AddressID: uuid.NewString(), LocalIP: "10.77.0.11", PublicIP: "1.1.1.1"}}
	ticket := func(g productaccess.Assignment, binding productaccess.Binding, proof exitrights.SharedProof, revision int64) uuid.UUID {
		return membership.SharedTicket(g, binding.BindingID, binding.NodeID, proof, revision)
	}
	id := ticket(a, b, p, 9)
	if !productaccess.IsSharedTicket(id) || productaccess.IsSharedTicket(a.LeaseID) || productaccess.IsSharedTicket(uuid.Nil) {
		t.Fatal("ticket namespace")
	}
	p.Revision++
	p.Source.ExpiresAt = time.Now().Add(time.Minute)
	if ticket(a, b, p, 9) != id {
		t.Fatal("a fresh observation or another slot changed the ticket")
	}
	if ticket(a, b, p, 10) == id {
		t.Fatal("different initial reservation revision reused ticket")
	}
	for i, mutate := range []func(*productaccess.Assignment, *productaccess.Binding, *exitrights.SharedProof){
		func(a *productaccess.Assignment, _ *productaccess.Binding, _ *exitrights.SharedProof) {
			a.ID = uuid.New()
		},
		func(a *productaccess.Assignment, _ *productaccess.Binding, _ *exitrights.SharedProof) {
			a.UserID = uuid.New()
		},
		func(a *productaccess.Assignment, _ *productaccess.Binding, _ *exitrights.SharedProof) {
			a.ProductID = uuid.New()
		},
		func(_ *productaccess.Assignment, b *productaccess.Binding, _ *exitrights.SharedProof) {
			b.BindingID = uuid.New()
		},
		func(_ *productaccess.Assignment, b *productaccess.Binding, _ *exitrights.SharedProof) {
			b.NodeID = uuid.New()
		},
		func(_ *productaccess.Assignment, _ *productaccess.Binding, p *exitrights.SharedProof) {
			p.SquadID = uuid.New()
		},
		func(_ *productaccess.Assignment, _ *productaccess.Binding, p *exitrights.SharedProof) {
			p.Source.AddressID = uuid.NewString()
		},
		func(_ *productaccess.Assignment, _ *productaccess.Binding, p *exitrights.SharedProof) {
			p.Source.LocalIP = "10.77.0.12"
			p.Source.AddressID = exitrights.StableAddressID(b.NodeID, "eth0", p.Source.LocalIP).String()
		},
		func(_ *productaccess.Assignment, _ *productaccess.Binding, p *exitrights.SharedProof) {
			p.Source.PublicIP = "8.8.8.8"
		},
	} {
		g, binding, proof := a, b, p
		mutate(&g, &binding, &proof)
		if ticket(g, binding, proof, 9) == id {
			t.Errorf("changed reservation accepted %d", i)
		}
	}
	input := &productAccessInput{ID: a.ID.String(), RawBody: []byte(fmt.Sprintf(`{"expectedVersion":1,"action":"attach","leaseId":"%s","leaseVersion":9}`, id))}
	if _, ok := parsePersonalChange(input); ok {
		t.Fatal("private attach accepted a server-only ticket")
	}
}

func TestSharedSourceChangesAndIsolation(t *testing.T) {
	a, b := personalCommandFixture()
	address := uuid.NewString()
	parse := func(rev, addr, extra string) bool {
		in := productAccessInput{ID: a.ID.String(), RawBody: []byte(fmt.Sprintf(`{"expectedVersion":1,"action":"attachShared","expectedRevision":%s,"addressId":"%s"%s}`, rev, addr, extra))}
		_, ok := parsePersonalChange(&in)
		return ok
	}
	if !parse("1", address, "") || parse("0", address, "") || parse("null", address, "") || parse("1.5", address, "") || parse("1", uuid.Nil.String(), "") || parse("1", address, `,"userId":"x"`) || parse("1", address, `,"expectedRevision":1`) {
		t.Fatal("invalid shared attach parsing")
	}
	other := a
	other.ID, other.UserID, other.LeaseID = uuid.New(), uuid.New(), uuid.New()
	check := func(multi bool) bool {
		policy := &productaccess.Policy{Bindings: []productaccess.Binding{b}, Assignments: []productaccess.Assignment{a, other}}
		_, ok := sourceBinding(policy, a, b.BindingID, b.NodeID, time.Now(), multi)
		return ok
	}
	if check(false) || !check(true) {
		t.Fatal("multi-source capability decision")
	}
	other.LeaseID = a.LeaseID
	if check(true) {
		t.Fatal("shared lease identity")
	}
	other.LeaseID, other.UserID = uuid.New(), a.UserID
	if check(true) {
		t.Fatal("multiple sources on the same user")
	}
}
