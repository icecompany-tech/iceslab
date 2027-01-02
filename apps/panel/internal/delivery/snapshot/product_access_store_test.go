package snapshot_test

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

func TestManagedProductPostgresOperatorCatalog(t *testing.T) {
	ctx, tx, exec := projectionTables(t)
	for _, table := range []string{"group_members", "group_profiles", "group_hosts"} {
		exec("CREATE TEMP TABLE " + table + " AS SELECT * FROM public." + table + " WITH NO DATA")
	}
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	product, profile, user, squadA, squadB := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	node, replacementNode, original, replacement := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	a, b, moved := uuid.New(), uuid.New(), uuid.New()
	for _, n := range []uuid.UUID{node, replacementNode} {
		exec(`INSERT INTO nodes(id,name,address,country_code,status) VALUES ($1,'fixture','192.0.2.20','DE','online')`, n)
	}
	exec(`INSERT INTO profiles(id,protocol,enabled,config) VALUES ($1,'xray',true,'{"subprotocol":"vless","network":"raw","security":"tls","tlsServerName":"tls.example"}')`, profile)
	exec(`INSERT INTO profile_node_bindings(id,profile_id,node_id,enabled,port) VALUES ($1,$3,$4,true,443),($2,$3,$5,true,443)`, original, replacement, profile, node, replacementNode)
	exec(`INSERT INTO hosts(id,binding_id,remark,enabled,address_override,is_hidden) VALUES
        ($1,$4,'Alias A',true,'alias-a.example',false),($2,$4,'Alias B',true,'alias-b.example',false),($3,$5,'Replacement',true,'moved.example',false)`, a, b, moved, original, replacement)
	exec(`INSERT INTO group_members(user_id,group_id) VALUES ($1,$2),($1,$3)`, user, squadA, squadB)
	exec(`INSERT INTO group_profiles(profile_id,group_id) VALUES ($1,$2),($1,$3)`, profile, squadA, squadB)
	exec(`INSERT INTO group_hosts(host_id,group_id) VALUES ($1,$4),($2,$5),($3,$4)`, a, b, moved, squadA, squadB)

	const token = "synthetic-product-subscription-token"
	digest := sha256.Sum256([]byte(token))
	account := contract.UserRecord{ID: user.String(), Status: "active", TokenSHA256: hex.EncodeToString(digest[:]), SquadIDs: []string{squadA.String(), squadB.String()}}
	account.Credentials.XrayUUID = user.String()
	groups := []contract.SquadRecord{
		{ID: squadA.String(), HostGrant: &contract.SquadHostGrant{ProfileIDs: []string{profile.String()}, HostIDs: []string{a.String(), moved.String()}}},
		{ID: squadB.String(), HostGrant: &contract.SquadHostGrant{ProfileIDs: []string{profile.String()}, HostIDs: []string{b.String()}}},
	}

	assignment := uuid.New()
	exec(`INSERT INTO panel.product_access_products(product_id,version) VALUES ($1,1)`, product)
	exec(`INSERT INTO panel.product_access_bindings(binding_id,product_id,node_id,profile_id,version,active) VALUES ($1,$3,$4,$6,1,true),($2,$3,$5,$6,1,false)`, original, replacement, product, node, replacementNode, profile)
	exec(`INSERT INTO panel.product_access_assignments(id,product_id,squad_id,version,denied,revoked,lease_id,lease_version,expires_at)
        VALUES ($1,$2,$3,1,false,false,$4,0,$5)`, assignment, product, squadA, uuid.Nil, at.Add(time.Hour))

	check := func(host string) {
		t.Helper()
		catalog, err := snapshot.OperatorCatalog(ctx, tx, user, account, groups, func(hosts []snapshot.DirectHost) ([]snapshot.DirectHost, error) { return hosts, nil })
		if err != nil {
			t.Fatal(err)
		}
		m := mirror.New(kernel.FixedClock(at))
		if err := m.Apply("postgres-product", catalog, nil); err != nil {
			t.Fatal(err)
		}
		sub, ok := m.Lookup(account.TokenSHA256)
		if !ok {
			t.Fatal("operator catalog omitted seeded user")
		}
		list, err := sub.OperatorEndpoints(at, "")
		if err != nil {
			t.Fatal(err)
		}
		raw, err := m.DirectBody(token, "raw")
		if err != nil {
			t.Fatal(err)
		}
		want := []string{}
		if host != "" {
			want = append(want, host)
		}
		got := make([]string, 0, len(list.Endpoints))
		for _, endpoint := range list.Endpoints {
			got = append(got, endpoint.Host)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("operator hosts = %v, want %v", got, want)
		}
		for _, endpoint := range []string{"alias-a.example", "alias-b.example", "moved.example"} {
			if strings.Contains(raw, endpoint) != (endpoint == host) {
				t.Errorf("wrong subscription visibility for %s", endpoint)
			}
		}
	}
	check("alias-a.example")
	exec(`UPDATE panel.product_access_bindings SET active=(binding_id=$1), version=2 WHERE product_id=$2`, replacement, product)
	check("moved.example")
	exec(`UPDATE panel.product_access_assignments SET revoked=true,version=2 WHERE id=$1`, assignment)
	check("")
}
