package hostcreate

import (
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostcreate/sqlcgen"
)

func TestMieruGateChecksAllPeerMTUs(t *testing.T) {
	profile := sqlcgen.HostProfileRow{Protocol: "mieru", Config: []byte(`{"mtu":1420}`)}
	matching := sqlcgen.OccupiedAdaptersRow{
		Protocol: "mieru", Config: []byte(`{"mtu":1420}`),
		Overrides: []byte(`{"mtu":null,"hasMtu":false}`), HeldBy: "matching",
	}
	different := matching
	different.Overrides = []byte(`{"mtu":1421,"hasMtu":true}`)
	different.HeldBy = "different"
	for _, tc := range []struct {
		name string
		rows []sqlcgen.OccupiedAdaptersRow
	}{
		{"1420_then_1421", []sqlcgen.OccupiedAdaptersRow{matching, different}},
		{"1421_then_1420", []sqlcgen.OccupiedAdaptersRow{different, matching}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := catalogGates("node", uuid.New(), profile, tc.rows)
			r := refusal(t, err, "MIERU_MTU_MISMATCH")
			if r.Status != 409 || r.Body["mtu"] != float64(1421) ||
				r.Body["wanted"] != float64(1420) || r.Body["heldBy"] != "different" {
				t.Fatal("expected the conflicting peer in the 409 response")
			}
		})
	}
	if err := catalogGates("node", uuid.New(), profile, []sqlcgen.OccupiedAdaptersRow{matching, matching}); err != nil {
		t.Fatalf("two matching peers must be accepted: %v", err)
	}
}

func TestSingletonMieruConflictingPeerLeavesNoEffects(t *testing.T) {
	f := setup(t)
	profile := f.profile(t, "mieru", nil, nil, `{"mtu":1420}`)
	ports := []int{15520, 15521, 15522}
	bindings := make([]uuid.UUID, 0, len(ports))
	for _, port := range ports {
		h, err := f.create(t, profile, port, nil)
		if err != nil {
			t.Fatalf("seed matching Mieru binding: %v", err)
		}
		bindings = append(bindings, h.BindingID)
	}
	for _, conflict := range bindings[1:] {
		if _, err := f.db.Exec(t.Context(), `UPDATE profile_node_bindings
			SET overrides=CASE WHEN id=$1 THEN '{"mtu":1421}'::jsonb ELSE NULL END
			WHERE id IN ($2,$3)`, conflict, bindings[1], bindings[2]); err != nil {
			t.Fatalf("set conflicting peer MTU: %v", err)
		}
		for _, tc := range []struct {
			port int
			opts map[string]any
		}{
			{ports[0], map[string]any{"bindingId": bindings[0]}},
			{ports[0], nil},
			{15523, nil},
		} {
			_, err := f.create(t, profile, tc.port, tc.opts)
			if r := refusal(t, err, "MIERU_MTU_MISMATCH"); r.Status != 409 {
				t.Fatal("expected conflict status 409")
			}
			f.counts(t, 3, 3, 3)
		}
	}
}
