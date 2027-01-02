package parity_test

import (
	"encoding/json"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestNativeProfileTestConnectApprovedBinding(t *testing.T) {
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	peers, err := json.Marshal(map[string]string{net.JoinHostPort("approved.test", strconv.Itoa(port)): ln.Addr().String()})
	if err != nil {
		t.Fatal(err)
	}
	withNativeOperatorPeers(t, string(peers), func(f nativeOperator) {
		node, profile, binding, host := uuid.New(), uuid.New(), uuid.New(), uuid.New()
		f.exec("INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,$2,'192.0.2.15','online',decode('00','hex'),now())", node, node.String())
		f.cleanup(func() { f.exec("DELETE FROM nodes WHERE id=$1", node) })
		f.exec("INSERT INTO profiles(id,name,protocol,config,enabled) VALUES($1,$2,'hysteria','{}',true)", profile, profile.String())
		f.cleanup(func() { f.exec("DELETE FROM profiles WHERE id=$1", profile) })
		f.exec("INSERT INTO profile_node_bindings(id,profile_id,node_id,port,public_host,public_port,transport,enabled) VALUES($1,$2,$3,443,'approved.test',$4,'udp',true)", binding, profile, node, port)
		f.cleanup(func() { f.exec("DELETE FROM profile_node_bindings WHERE id=$1", binding) })
		f.exec("INSERT INTO hosts(id,binding_id,remark,priority,enabled,updated_at) VALUES($1,$2,'fixture',0,true,now())", host, binding)
		f.cleanup(func() { f.exec("DELETE FROM hosts WHERE id=$1", host) })
		token := f.token(`["profiles:write"]`, nil)
		check := func(endpoint string, want bool) {
			t.Helper()
			status, body := f.call(http.MethodPost, "/api/profiles/"+profile.String()+"/test-connect", token, "{}")
			results, ok := body["results"].([]any)
			if status != 200 || !ok || len(results) != 1 {
				t.Fatalf("status=%d results=%d", status, len(results))
			}
			r, _ := results[0].(map[string]any)
			note, _ := r["notes"].(string)
			if r["ok"] != want || r["endpoint"] != endpoint || r["port"] != float64(port) || r["bindingId"] != binding.String() || r["hostId"] != host.String() || r["probe"] != "tcp" || !strings.Contains(note, "UDP") {
				t.Fatal("unexpected binding result")
			}
			if !want && r["error"] != "endpoint not approved" {
				t.Fatal("unexpected public failure")
			}
		}
		check("approved.test", true)
		if err := ln.SetDeadline(time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		conn, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		conn.Close()
		f.exec("UPDATE hosts SET address_override='127.0.0.1' WHERE id=$1", host)
		check("127.0.0.1", false)
		if err := ln.SetDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		conn, err = ln.Accept()
		if err == nil {
			conn.Close()
			t.Fatal("unapproved override reached listener")
		}
		if e, ok := err.(net.Error); !ok || !e.Timeout() {
			t.Fatal(err)
		}
	})
}
