package hostcreate

import (
	"testing"

	"github.com/google/uuid"
	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
)

func assertHostFixtureEmpty(t *testing.T, f *fixture, profile uuid.UUID) {
	t.Helper()
	var bindings, hosts, revision int
	if err := f.db.QueryRow(t.Context(), `
		SELECT
		  (SELECT count(*) FROM profile_node_bindings WHERE profile_id=$1),
		  (SELECT count(*) FROM hosts h JOIN profile_node_bindings b ON b.id=h.binding_id WHERE b.profile_id=$1),
		  (SELECT desired_revision FROM nodes WHERE id=$2)`, profile, f.node).Scan(&bindings, &hosts, &revision); err != nil {
		t.Fatal("read failed host fixture", err)
	}
	if bindings != 0 || hosts != 0 || revision != 0 {
		t.Fatalf("refused create left bindings=%d hosts=%d desiredRevision=%d", bindings, hosts, revision)
	}
	rows, err := catalog.NewHosts(f.db).List(t.Context(), catalog.HostFilter{ProfileID: &profile})
	if err != nil {
		t.Fatal("read host catalog", err)
	}
	if len(rows) != 0 {
		t.Fatalf("refused create appeared in host catalog: %d rows", len(rows))
	}
}

func TestCreateHostRefusalsLeaveCatalogAndAgentStateUntouched(t *testing.T) {
	t.Run("missing core", func(t *testing.T) {
		f := setup(t)
		p := f.profile(t, "xray", nil, nil, `{}`)
		if _, err := f.create(t, p, 24443, nil); err != nil {
			t.Fatal("seed host for missing-core reuse", err)
		}
		f.fail = "core"
		if _, err := f.create(t, p, 24443, nil); err == nil {
			t.Fatal("missing core was accepted")
		}
		var hosts, revision int
		if err := f.db.QueryRow(t.Context(), `SELECT count(*), (SELECT desired_revision FROM nodes WHERE id=$1) FROM hosts h JOIN profile_node_bindings b ON b.id=h.binding_id WHERE b.profile_id=$2`, f.node, p).Scan(&hosts, &revision); err != nil {
			t.Fatal("read refused reuse state", err)
		}
		if hosts != 1 || revision != 1 {
			t.Fatalf("missing-core refusal changed state: hosts=%d desiredRevision=%d", hosts, revision)
		}
	})
	t.Run("incompatible singbox parameters", func(t *testing.T) {
		f := setup(t)
		p := f.profile(t, "xray", "singbox", nil, `{"network":"ws"}`)
		if _, err := f.create(t, p, 24444, nil); err == nil {
			t.Fatal("incompatible sing-box parameters were accepted")
		} else {
			refusal(t, err, "SINGBOX_XRAY_FAMILY")
		}
		assertHostFixtureEmpty(t, f, p)
	})
	t.Run("unknown dependency state", func(t *testing.T) {
		f := setup(t)
		p := f.profile(t, "xray", nil, nil, `{}`)
		f.fail = "new"
		if _, err := f.create(t, p, 24445, nil); err == nil {
			t.Fatal("unknown dependency state was accepted")
		} else {
			refusal(t, err, "test-new")
		}
		assertHostFixtureEmpty(t, f, p)
	})
}

func TestCreateHostAWGMismatchDoesNotCreateSecondBindingOrHost(t *testing.T) {
	f := setup(t)
	firstProfile := f.profile(t, "amneziawg", nil, nil, `{"subnet":"10.77.0.1/24"}`)
	if _, err := f.create(t, firstProfile, 25000, nil); err != nil {
		t.Fatal("create first AWG host", err)
	}
	secondProfile := f.profile(t, "amneziawg", nil, 3, `{"subnet":"10.77.0.128/25"}`)
	if _, err := f.create(t, secondProfile, 25001, nil); err == nil {
		t.Fatal("overlapping AWG generation was accepted")
	} else {
		refusal(t, err, "AWG_SUBNET_OVERLAP")
	}
	var bindings, hosts, revision int
	if err := f.db.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE profile_id=$1 OR profile_id=$2), count(*) FROM profile_node_bindings b LEFT JOIN hosts h ON h.binding_id=b.id WHERE b.node_id=$3`, firstProfile, secondProfile, f.node).Scan(&bindings, &hosts); err != nil {
		t.Fatal(err)
	}
	if err := f.db.QueryRow(t.Context(), "SELECT desired_revision FROM nodes WHERE id=$1", f.node).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	if bindings != 1 || hosts != 1 || revision != 1 {
		t.Fatalf("AWG refusal changed catalog bindings=%d hosts=%d desiredRevision=%d", bindings, hosts, revision)
	}
}

func TestCreateHostReusesBindingButStoresEachHost(t *testing.T) {
	f := setup(t)
	p := f.profile(t, "xray", nil, nil, `{}`)
	first, err := f.create(t, p, 24446, map[string]any{"remark": "first"})
	if err != nil {
		t.Fatal("create first host", err)
	}
	second, err := f.create(t, p, 24446, map[string]any{"remark": "second"})
	if err != nil {
		t.Fatal("create second host", err)
	}
	if first.BindingID != second.BindingID || first.ID == second.ID {
		t.Fatalf("binding was not reused safely: first=%+v second=%+v", first, second)
	}
	var bindings, hosts, revision int
	if err := f.db.QueryRow(t.Context(), `SELECT count(*) FROM profile_node_bindings WHERE profile_id=$1`, p).Scan(&bindings); err != nil {
		t.Fatal(err)
	}
	if err := f.db.QueryRow(t.Context(), `SELECT count(*) FROM hosts WHERE binding_id=$1`, first.BindingID).Scan(&hosts); err != nil {
		t.Fatal(err)
	}
	if err := f.db.QueryRow(t.Context(), "SELECT desired_revision FROM nodes WHERE id=$1", f.node).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	if bindings != 1 || hosts != 2 || revision != 2 {
		t.Fatalf("reuse changed wrong state: bindings=%d hosts=%d desiredRevision=%d", bindings, hosts, revision)
	}
	rows, err := catalog.NewHosts(f.db).List(t.Context(), catalog.HostFilter{BindingID: &first.BindingID})
	if err != nil {
		t.Fatal("read host catalog", err)
	}
	if len(rows) != 2 {
		t.Fatalf("host catalog has %d hosts, want 2", len(rows))
	}
}
