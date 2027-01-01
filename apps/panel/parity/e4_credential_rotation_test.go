package parity_test

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
)

type rotationInput struct {
	profile, binding uuid.UUID
	node, server     string
	port             int
}

type rotationAccount struct {
	id, xray                                uuid.UUID
	token, private, public, hysteria, naive string
	peers                                   [2]uuid.UUID
	ips                                     [2]string
}

type rotationSample struct {
	Public    string
	Addresses [2]string
	Files     [2]string
}
type rotationBridge interface {
	Start(*testing.T, rotationSetup, chan<- entryJobCommand) (string, func())
	Probe(*testing.T, []rotationSample)
	Link(*testing.T, string)
}
type rotationSetup struct {
	CA, Cert, Key, Client []byte
	Geometry              json.RawMessage
	Servers               [2]string
	Bindings              [4]string
}
type rotationSamples struct {
	Pending  func(*testing.T, productAccessOperator, uuid.UUID, entryJobCommand, <-chan entryJobCommand) (entryJobCommand, int64) `json:"-"`
	Bridge   rotationBridge                                                                                                       `json:"-"`
	Servers  [2]string
	Geometry json.RawMessage
	Records  []rotationSample
}

// The API, mirror, River and mTLS transport are real. Only the receiving
// agent is simulated. This default run exports no files to the tunnel lab.
func TestE4CredentialRotationPostgres(t *testing.T) {
	checkCredentialRotation(t, nil)
}

func checkCredentialRotation(t *testing.T, samples *rotationSamples) {
	withE4SubscriptionRuntime(t, func(f productAccessOperator) {
		x := seedProductAccessFixture(t, f)
		f.login(t)
		received := make(chan entryJobCommand, 8)
		ca, caKey, caPEM, _ := jobCert(t, nil, nil, 1, 0)
		_, _, cert, key := jobCert(t, ca, caKey, 2, x509.ExtKeyUsageServerAuth)
		_, _, client, priv := jobCert(t, ca, caKey, 3, x509.ExtKeyUsageClientAuth)
		f.exec("INSERT INTO keygen_ca(id,cert_pem,private_key_pem,panel_client_cert_pem,panel_client_key_pem) VALUES(1,$1,'fixture',$2,$3)", string(caPEM), string(client), string(priv))
		inputs := rotationInputs(t, f, x, samples)
		var addr string
		if samples != nil && samples.Bridge != nil {
			setup := rotationSetup{CA: caPEM, Cert: cert, Key: key, Client: client, Geometry: samples.Geometry, Servers: samples.Servers, Bindings: [4]string{inputs[0].binding.String(), inputs[1].binding.String(), x.bindingA.String(), x.bindingB.String()}}
			var stop func()
			addr, stop = samples.Bridge.Start(t, setup, received)
			defer stop()
		} else {
			server := jobAgent(t, ca, cert, key, func(w http.ResponseWriter, r *http.Request) {
				var c entryJobCommand
				if r.Method != "POST" || r.TLS == nil || len(r.TLS.VerifiedChains) == 0 ||
					json.NewDecoder(r.Body).Decode(&c) != nil || c.Revision <= 0 ||
					c.Add == nil && r.URL.RequestURI() != "/reconcileUser" ||
					c.Add != nil && (c.Add.InboundIDs == nil || r.URL.RequestURI() != "/v2/reconcileUser") {
					t.Error("unexpected credential delivery")
					w.WriteHeader(409)
					return
				}
				select {
				case received <- c:
				default:
					t.Error("duplicate delivery")
					w.WriteHeader(409)
					return
				}
				w.Header().Set("X-IceSlab-AWG-Check", "1")
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "userId": c.UserID, "revision": c.Revision})
			})
			defer server.Close()
			addr = server.Listener.Addr().String()
		}
		f.exec("UPDATE nodes SET address=$1,intended_engines=ARRAY['xray','amneziawg'] WHERE id=$2", addr, x.node)
		ctx, cancel := context.WithCancel(f.ctx)
		done := make(chan error, 1)
		go func() { done <- membership.Run(ctx, f.pool, slog.New(slog.DiscardHandler)) }()
		defer func() {
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Error("membership shutdown")
				}
			case <-time.After(16 * time.Second):
				t.Error("worker shutdown timeout")
			}
			if len(received) != 0 {
				t.Error("unaccounted membership command")
			}
		}()
		var revision int64
		var receiptAt time.Time
		var pendingJob int64
		awaitReceipt := func(id uuid.UUID, action string) {
			t.Helper()
			deadline := time.Now().Add(6 * time.Second)
			for {
				var ack bool
				err := f.pool.QueryRow(ctx, `SELECT count(*)=1 FROM panel.river_job WHERE kind='membership_node'
     AND args->>'userId'=$1 AND args->>'nodeId'=$2 AND state='completed'
     AND metadata#>>'{output,state}'='acknowledged' AND metadata#>>'{output,action}'=$4
     AND metadata#>>'{output,revision}'=$3 AND ($5::bigint=0 OR id=$5)`, id.String(), x.node.String(), fmt.Sprint(revision), action, pendingJob).Scan(&ack)
				if err != nil || time.Now().After(deadline) {
					t.Fatal("missing exact durable receipt")
				}
				if ack {
					pendingJob = 0
					receiptAt = time.Now()
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
		}

		deliver := func(id uuid.UUID) rotationAccount {
			t.Helper()
			var cmd entryJobCommand
			select {
			case cmd = <-received:
			case <-time.After(12 * time.Second):
				t.Fatal("missing credential delivery")
			}
			if cmd.UserID != id || cmd.Add == nil || cmd.Add.InboundIDs == nil || cmd.Add.UserID != id.String() || cmd.Revision <= revision {
				t.Fatal("stale or foreign delivery")
			}
			if samples != nil && samples.Pending != nil && len(samples.Records) == 2 {
				cmd, pendingJob = samples.Pending(t, f, x.node, cmd, received)
			}
			revision = cmd.Revision
			want := []string{x.bindingA.String(), x.bindingB.String(), inputs[0].binding.String(), inputs[1].binding.String()}
			slices.Sort(want)
			slices.Sort(*cmd.Add.InboundIDs)
			if !slices.Equal(*cmd.Add.InboundIDs, want) {
				t.Fatalf("scope mismatch, got %d bindings", len(*cmd.Add.InboundIDs))
			}
			current := readRotationAccount(t, f, inputs, id)
			c := cmd.Add.Credentials
			if c.XrayUUID != current.xray.String() || c.AmneziaWGPublicKey != current.public ||
				c.AmneziaWGAllowedIP != current.ips[0] || c.AmneziaWGAllowedIP3 != current.ips[1] {
				t.Fatal("mTLS credentials or address mismatch")
			}
			awaitReceipt(id, "add")
			files := checkRotationFiles(t, f, inputs, current)
			if samples != nil && (samples.Bridge != nil || len(samples.Records) < 4) {
				samples.Records = append(samples.Records, rotationSample{Public: c.AmneziaWGPublicKey, Addresses: [2]string{c.AmneziaWGAllowedIP, c.AmneziaWGAllowedIP3}, Files: files})
				if samples.Bridge != nil && len(samples.Records) >= 2 {
					samples.Bridge.Probe(t, samples.Records)
				}
			}
			return current
		}
		create := func(name string) rotationAccount {
			t.Helper()
			code, body := f.request(t, true, "POST", "/api/users", map[string]any{"username": name, "groupIds": []string{x.group.String()}}, f.origin)
			id, err := uuid.Parse(mapString(body, "id"))
			if (code != 200 && code != 201) || err != nil {
				t.Fatalf("create test user HTTP %d", code)
			}
			f.cleanup(func() { f.exec("DELETE FROM users WHERE id=$1", id) })
			a := deliver(id)
			if mapString(body, "subscriptionToken") != a.token {
				t.Fatal("wrong initial URL")
			}
			return a
		}
		a, b := create("rotation-a"), create("rotation-b")
		if a.id == b.id || a.public == b.public || a.ips[0] == b.ips[0] || a.ips[1] == b.ips[1] {
			t.Fatal("shared identity")
		}
		rotationPage(t, f, a.token, "active")
		first := a
		files := checkRotationFiles(t, f, inputs, a)
		rotated, body := f.request(t, true, "POST", "/api/users/"+a.id.String()+"/rotate-subscription", nil, f.origin)
		if rotated != 200 || mapString(body, "id") != a.id.String() {
			t.Fatalf("rotate HTTP %d", rotated)
		}
		a.token = mapString(body, "subscriptionToken")
		if a.token == "" || a.token == first.token || readRotationAccount(t, f, inputs, a.id) != a {
			t.Fatal("rotation changed credentials or reused link")
		}
		rotationPage(t, f, first.token, "missing")
		rotationPage(t, f, a.token, "active")
		if code, _ := rawSubscription(t, f, first.token); code != 404 || checkRotationFiles(t, f, inputs, a) != files {
			t.Fatal("wrong rotated URL or changed WGConf")
		}
		if samples != nil && samples.Bridge != nil {
			samples.Bridge.Link(t, "rotated")
		}
		prior := []rotationAccount{first}
		for range 2 {
			prior = append(prior, a)
			code, body := f.request(t, true, "POST", "/api/users/"+a.id.String()+"/reissue-credentials", nil, f.origin)
			if code != 200 || mapString(body, "id") != a.id.String() {
				t.Fatalf("reissue HTTP %d", code)
			}
			measured := watchRotationPage(f, "reissue", a.token, "missing")
			next := deliver(a.id)
			measured(t, receiptAt)
			rotationPage(t, f, next.token, "active")
			if next.token != mapString(body, "subscriptionToken") || next.peers != a.peers || next.ips != a.ips {
				t.Fatal("incomplete credential change or replaced peer")
			}
			for _, old := range prior {
				if next.token == old.token || next.private == old.private || next.public == old.public ||
					next.xray == old.xray || next.naive == old.naive || next.hysteria == old.hysteria {
					t.Fatal("reused prior credentials")
				}
				if code, _ := rawSubscription(t, f, old.token); code != 404 {
					t.Fatalf("prior URL HTTP %d", code)
				}
			}
			if readRotationAccount(t, f, inputs, b.id) != b {
				t.Fatal("control identity changed")
			}
			checkRotationFiles(t, f, inputs, b)
			a = next
		}
		code, _ := f.request(t, true, "PUT", "/api/users/"+a.id.String(), map[string]any{"status": "disabled"}, f.origin)
		if code != http.StatusOK {
			t.Fatalf("disable HTTP %d", code)
		}
		measured := watchRotationPage(f, "disable", a.token, "disabled")
		select {
		case cmd := <-received:
			if cmd.UserID != a.id || cmd.Add != nil || cmd.Revision <= revision {
				t.Fatal("invalid disable delivery")
			}
			revision = cmd.Revision
		case <-time.After(12 * time.Second):
			t.Fatal("disable delivery timeout")
		}
		awaitReceipt(a.id, "remove")
		measured(t, receiptAt)
		deadline := time.Now().Add(8 * time.Second)
		for {
			code, body := rawSubscription(t, f, a.token)
			var status struct {
				Reason string `json:"reason"`
			}
			if code == 403 && json.Unmarshal([]byte(body), &status) == nil && status.Reason == "DISABLED" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("disabled subscription HTTP %d", code)
			}
			time.Sleep(100 * time.Millisecond)
		}
		if readRotationAccount(t, f, inputs, b.id) != b {
			t.Fatal("neighbor changed after disable")
		}
		checkRotationFiles(t, f, inputs, b)
		if samples != nil && samples.Bridge != nil {
			samples.Records = append(samples.Records, rotationSample{})
			samples.Bridge.Probe(t, samples.Records)
		}
		code, _ = f.request(t, true, "PUT", "/api/users/"+a.id.String(), map[string]any{"status": "active"}, f.origin)
		if code != http.StatusOK {
			t.Fatalf("restore HTTP %d", code)
		}
		measured = watchRotationPage(f, "restore", a.token, "active")
		if deliver(a.id) != a || readRotationAccount(t, f, inputs, b.id) != b {
			t.Fatal("account or neighbor changed on restore")
		}
		measured(t, receiptAt)
		checkRotationFiles(t, f, inputs, b)
		for _, old := range prior {
			if code, _ := rawSubscription(t, f, old.token); code != 404 {
				t.Fatalf("retired URL after restore HTTP %d", code)
			}
		}
		rotationPage(t, f, a.token, "active")
		code, body = f.request(t, true, "POST", "/api/users/"+a.id.String()+"/revoke", nil, f.origin)
		if code != 200 || mapString(body, "id") != a.id.String() {
			t.Fatalf("revoke link HTTP %d", code)
		}
		rotationPage(t, f, a.token, "revoked")
		status, data := rawSubscription(t, f, a.token)
		var denial struct {
			Reason string `json:"reason"`
		}
		if status != 403 || json.Unmarshal([]byte(data), &denial) != nil || denial.Reason != "REVOKED" {
			t.Fatalf("revoked RAW HTTP %d", status)
		}
		if readRotationAccount(t, f, inputs, b.id) != b {
			t.Fatal("neighbor changed after revoke")
		}
		checkRotationFiles(t, f, inputs, b)
		if samples != nil && samples.Bridge != nil {
			samples.Bridge.Link(t, "revoked")
		}
	})
}

// Check the public page separately from the operator response and RAW.
func rotationPage(t *testing.T, f productAccessOperator, token, state string) {
	t.Helper()
	if failure := checkRotationPage(f, token, state); failure != "" {
		t.Fatal(failure)
	}
}

// The public mirror and River advance independently after the API reply.
// Measure the first observed results, never the duration of the packet probes.
func watchRotationPage(f productAccessOperator, op, token, state string) func(*testing.T, time.Time) {
	start := time.Now()
	type observation struct {
		at      time.Time
		failure string
	}
	result := make(chan observation, 1)
	go func() {
		failure := checkRotationPage(f, token, state)
		result <- observation{time.Now(), failure}
	}()
	return func(t *testing.T, ack time.Time) {
		t.Helper()
		page := <-result
		if page.failure != "" {
			t.Fatal(page.failure)
		}
		if ack.Before(start) {
			t.Fatal("missing fresh receipt timestamp")
		}
		t.Logf("U3 timing %s page_ms=%d ack_ms=%d", op, page.at.Sub(start).Milliseconds(), ack.Sub(start).Milliseconds())
	}
}

func checkRotationPage(f productAccessOperator, token, state string) string {
	want := map[string]int{"active": 200, "revoked": 403, "disabled": 403, "missing": 404}[state]
	deadline := time.Now().Add(8 * time.Second)
	for {
		req, err := http.NewRequestWithContext(f.ctx, http.MethodGet, "http://"+f.sub.Listen+"/v1/subscriptions/"+url.PathEscape(token), nil)
		if err != nil {
			return "page request"
		}
		req.Header.Set("X-Hwid", "e4-product-access-device")
		req.Header.Set("User-Agent", "e4-product-access-fixture")
		res, err := f.anon.Do(req)
		if err != nil {
			return "page response"
		}
		raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
		res.Body.Close()
		var view struct {
			User struct {
				Status string `json:"status"`
			} `json:"user"`
			URL  json.RawMessage `json:"subUrl"`
			Code string          `json:"error"`
		}
		if err != nil {
			return "read page"
		}
		if res.StatusCode == want {
			if json.Unmarshal(raw, &view) != nil {
				return "malformed page"
			}
			if state == "missing" {
				if view.Code != "NOT_FOUND" || strings.Contains(string(raw), token) {
					return "retired URL exposed"
				}
				return ""
			}
			if view.User.Status == state {
				if state == "revoked" && (len(view.URL) != 0 || strings.Contains(string(raw), token)) {
					return "revoked URL exposed"
				}
				if state == "active" && !strings.Contains(string(view.URL), "/sub/"+token) {
					return "wrong active URL"
				}
				return ""
			}
		}
		if time.Now().After(deadline) {
			return fmt.Sprintf("page expected %s HTTP %d", state, res.StatusCode)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func rotationInputs(t *testing.T, f productAccessOperator, x productAccessFixture, samples *rotationSamples) [2]rotationInput {
	t.Helper()
	dir := t.TempDir()
	geometry, _ := e4AccountGeometry(t)
	if samples != nil {
		samples.Geometry = geometry
	}
	var result [2]rotationInput
	for i := range result {
		private, err := ecdh.X25519().GenerateKey(rand.Reader)
		name := fmt.Sprintf("rotation-input-%d", i)
		if err != nil || os.WriteFile(filepath.Join(dir, name+".pub"), []byte(base64.StdEncoding.EncodeToString(private.PublicKey().Bytes())), 0600) != nil {
			t.Fatal("seed server key")
		}
		if samples != nil {
			samples.Servers[i] = base64.StdEncoding.EncodeToString(private.Bytes())
		}
		p := rotationInput{profile: uuid.New(), binding: uuid.New(), port: 51820 + i}
		p.server, _ = seedAWGInput(t, f, x, dir, name, p.profile, p.binding, p.port, fmt.Sprintf("10.%d.0.0/24", 66+i), i == 1, geometry)
		f.exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)", x.group, p.profile)
		var host uuid.UUID
		if err := f.pool.QueryRow(f.ctx, "SELECT id FROM hosts WHERE binding_id=$1", p.binding).Scan(&host); err != nil {
			t.Fatal("missing host")
		}
		digest := sha256.Sum256([]byte(host.String()))
		p.node = hex.EncodeToString(digest[:4])
		result[i] = p
	}
	f.exec("UPDATE hosts SET address_override='127.0.0.1' WHERE binding_id=ANY($1::uuid[])", []uuid.UUID{x.bindingA, x.bindingB})
	f.exec("UPDATE hosts SET address_override='192.0.2.1' WHERE binding_id=ANY($1::uuid[])", []uuid.UUID{result[0].binding, result[1].binding})
	f.exec("UPDATE hosts SET security_layer='none' WHERE binding_id=ANY($1::uuid[])", []uuid.UUID{x.bindingA, x.bindingB})
	f.exec(`UPDATE profiles SET config='{"subprotocol":"vless","security":"none","securityLayer":"none","flow":""}'::jsonb WHERE protocol='xray'`)
	// RunSub requires a managed catalog. Seed the group's existing grant
	// before starting River, so the first observed delivery is account creation.
	product := uuid.New()
	f.exec("INSERT INTO panel.product_access_products(product_id,version) VALUES($1,1)", product)
	f.exec(`INSERT INTO panel.product_access_bindings(binding_id,product_id,node_id,profile_id,version,active)
		SELECT id,$1,node_id,profile_id,1,true FROM profile_node_bindings WHERE id=$2`, product, x.bindingA)
	f.exec(`INSERT INTO panel.product_access_assignments(id,product_id,squad_id,version,denied,revoked,lease_id,lease_version,expires_at)
		VALUES($1,$2,$3,1,false,false,$4,0,$5)`, uuid.New(), product, x.group, uuid.Nil, time.Time{})
	return result
}

func readRotationAccount(t *testing.T, f productAccessOperator, inputs [2]rotationInput, id uuid.UUID) rotationAccount {
	t.Helper()
	a := rotationAccount{id: id}
	if err := f.pool.QueryRow(f.ctx, `SELECT subscription_token,xray_uuid,amneziawg_private_key,amneziawg_public_key,hysteria_password,naive_password
   FROM users WHERE id=$1 AND status='active' AND sub_revoked_at IS NULL`, id).
		Scan(&a.token, &a.xray, &a.private, &a.public, &a.hysteria, &a.naive); err != nil || a.token == "" || a.xray == uuid.Nil || a.naive == "" || a.hysteria == "" {
		t.Fatal("incomplete user credentials")
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(a.private)
	secret, parseErr := ecdh.X25519().NewPrivateKey(raw)
	if err != nil || parseErr != nil || base64.StdEncoding.EncodeToString(secret.PublicKey().Bytes()) != a.public {
		t.Fatal("invalid AWG key pair")
	}
	for i, p := range inputs {
		if err := f.pool.QueryRow(f.ctx, "SELECT id,ip FROM amneziawg_peers WHERE user_id=$1 AND profile_id=$2", id, p.profile).Scan(&a.peers[i], &a.ips[i]); err != nil || a.peers[i] == uuid.Nil || !strings.HasPrefix(a.ips[i], fmt.Sprintf("10.%d.0.", 66+i)) {
			t.Fatal("missing or wrong peer")
		}
	}
	return a
}

func checkRotationFiles(t *testing.T, f productAccessOperator, inputs [2]rotationInput, a rotationAccount) [2]string {
	var files [2]string
	t.Helper()
	raw := awaitRawSubscription(t, f, a.token, func(raw string) bool { return rawHasVLESSPort(raw, "443") && rawHasVLESSPort(raw, "444") })
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	if len(lines) != 2 {
		t.Fatal("expected exactly two RAW endpoints")
	}
	for _, line := range lines {
		uri, err := url.Parse(line)
		if err != nil || uri.Scheme != "vless" || uri.User == nil || uri.User.Username() != a.xray.String() || uri.Hostname() != "127.0.0.1" ||
			uri.Query().Get("type") != "raw" || uri.Query().Get("security") != "none" || uri.Query().Get("flow") != "" {
			t.Fatal("unexpected RAW identity")
		}
	}
	for i, p := range inputs {
		path := "http://" + f.sub.Listen + "/sub/" + url.PathEscape(a.token) + "?format=wgconf&node=" + p.node
		req, err := http.NewRequestWithContext(f.ctx, http.MethodGet, path, nil)
		if err != nil {
			t.Fatal("WGConf request")
		}
		req.Header.Set("X-Hwid", "e4-product-access-device")
		req.Header.Set("User-Agent", "e4-product-access-fixture")
		res, err := f.anon.Do(req)
		if err != nil {
			t.Fatal("fetch WGConf")
		}
		data, err := io.ReadAll(io.LimitReader(res.Body, 65536))
		res.Body.Close()
		body := string(data)
		if err != nil || res.StatusCode != 200 || strings.Count(body, "PrivateKey = ") != 1 || strings.Count(body, "Address = ") != 1 ||
			!strings.Contains(body, "Address = "+a.ips[i]+"/32\n") || !strings.Contains(body, "PrivateKey = "+a.private+"\n") ||
			!strings.Contains(body, "PublicKey = "+p.server+"\n") || !strings.Contains(body, fmt.Sprintf("Endpoint = 192.0.2.1:%d\n", p.port)) ||
			strings.Contains(body, "HeaderProtectionKey = ") != (i == 1) {
			t.Fatalf("WGConf mismatch input=%d HTTP=%d bytes=%d", i, res.StatusCode, len(data))
		}
		files[i] = body
	}
	return files
}
