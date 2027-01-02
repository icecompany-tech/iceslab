package snapshot_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
)

func TestPublicJSONSourcePreservesPresenceAndRejectsNestedLegacyData(t *testing.T) {
	ctx, db, exec := projectionTables(t)
	node, profile, binding, host := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO nodes(id,name,address,status) VALUES($1,'N','node.example','online')`, node)
	exec(`INSERT INTO profiles(id,protocol,enabled,config) VALUES($1,'xray',true,'{"subprotocol":"vmess","path":null,"realityPublicKey":"public","realityPrivateKey":"fixture-never-export"}')`, profile)
	exec(`INSERT INTO profile_node_bindings(id,profile_id,node_id,enabled,port) VALUES($1,$2,$3,true,443)`, binding, profile, node)
	exec(`INSERT INTO hosts(id,binding_id,remark,enabled,is_hidden,disable_for_formats) VALUES($1,$2,'Default',true,false,ARRAY['old','raw','old'])`, host, binding)
	get := func() snapshot.DirectHost {
		t.Helper()
		hosts, err := snapshot.ReadDirectHosts(ctx, db)
		if err != nil || len(hosts) != 1 {
			t.Fatalf("projected hosts %d, error %v", len(hosts), err)
		}
		return hosts[0]
	}
	f := snapshot.PublicJSONFields(get().Full.PublicJSON)
	if string(f["path"]) != "null" || f["serviceName"] != nil || string(f["publicKey"]) != `"public"` || string(f["engine"]) != `"xray"` {
		t.Fatal("optional VMess DTO fields lost")
	}
	var blocked []string
	if json.Unmarshal(f["disableForFormats"], &blocked) != nil || len(blocked) != 3 || blocked[0] != "old" || blocked[2] != "old" {
		t.Fatal("original blocked formats lost")
	}
	wire, _ := json.Marshal(get())
	if bytes.Contains(wire, []byte("fixture-never-export")) {
		t.Fatal("unexpected server field")
	}
	exec(`UPDATE profiles SET config='{"subprotocol":"vmess","path":{"key":"fixture-never-export"}}' WHERE id=$1`, profile)
	if h := get(); h.Full.PublicJSON != nil {
		t.Fatal("nested legacy object projected")
	}
	exec(`UPDATE profiles SET protocol='hysteria', config='{"obfsPassword":"synthetic-core-value","portHoppingStart":123.50}' WHERE id=$1`, profile)
	meta := get().Full.PublicJSON
	f = snapshot.PublicJSONFields(meta)
	if string(f["obfsState"]) != `"unavailable"` || string(f["portHoppingStart"]) != "123.5" || bytes.Contains(meta, []byte("synthetic-core-value")) {
		t.Fatal("presence-only projection or numeric conversion failed")
	}
}

func TestPublicJSONSnapshotRoundTripDoesNotInventMissingTraffic(t *testing.T) {
	doc := sample()
	n := int64(9007199254740993)
	doc.Users[0].TrafficUsedBytes = &n
	doc.DirectSettings = &snapshot.DirectSettings{Full: &snapshot.FullSettings{JSONCatalog: true}}
	doc.DirectHosts = []snapshot.DirectHost{}
	data, err := snapshot.Encode(doc)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := snapshot.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if !decoded.DirectSettings.Full.JSONCatalog || decoded.Users[0].TrafficUsedBytes == nil || *decoded.Users[0].TrafficUsedBytes != n || decoded.Users[1].TrafficUsedBytes != nil {
		t.Fatal("JSON completeness changed across wire")
	}
}
