package profilecreate

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/profileinput"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type testEffects struct {
	group uuid.UUID
	fail  string
}

func (e testEffects) AttachToAll(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	_, err := tx.Exec(ctx, "insert into group_profiles(group_id,profile_id) values ($1,$2)", e.group, id)
	if err != nil {
		return err
	}
	if e.fail == "attach" {
		return errors.New("synthetic refusal")
	}
	return nil
}
func (e testEffects) EnqueueProfileCreated(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	var ready bool
	err := tx.QueryRow(ctx, "select exists (select from profile_revisions r join group_profiles g using(profile_id) where profile_id=$1 and group_id=$2 and revision=1)", id, e.group).Scan(&ready)
	if err != nil {
		return err
	}
	if !ready || e.fail == "event" {
		return errors.New("synthetic refusal")
	}
	return nil
}

func fixture(t *testing.T) (*pgxpool.Pool, testEffects, string) {
	t.Helper()
	dsn := os.Getenv("PROFILE_CREATE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires an isolated migrated PROFILE_CREATE_TEST_DATABASE_URL")
	}
	ctx := context.Background()
	p, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open fixture")
	}
	t.Cleanup(p.Close)
	id := uuid.New()
	prefix := "pc-" + id.String() + "-"
	if _, err = p.Exec(ctx, "insert into groups(id,name,updated_at) values ($1,$2,now())", id, prefix); err != nil {
		t.Fatal("seed group")
	}
	t.Cleanup(func() {
		if _, err := p.Exec(ctx, "delete from profiles where starts_with(name,$1)", prefix); err != nil {
			t.Error("cleanup profiles")
		}
		if _, err := p.Exec(ctx, "delete from groups where id=$1", id); err != nil {
			t.Error("cleanup group")
		}
	})
	return p, testEffects{group: id}, prefix
}

func TestAllFamilies(t *testing.T) {
	pool, effects, prefix := fixture(t)
	w := NewWriter(pool, effects)
	ctx := context.Background()
	for _, tc := range []struct{ family, config, keep, drop string }{
		{"xray", `{"network":"ws","path":"/ws","serviceName":"stale","tcpUserTimeout":null}`, "path", "realityPrivateKey"},
		{"hysteria", `{"hostname":"test.invalid","portHoppingStart":2048,"portHoppingEnd":2050,"obfsPassword":"synthetic"}`, "hostname", "obfsPassword"},
		{"amneziawg", `{"subnet":"10.0.0.0/24","obfuscation":{"jc":2},"serverPrivateKey":"synthetic","serverPublicKey":"fixture"}`, "subnet", "serverPrivateKey"},
		{"naive", `{"hostname":"test.invalid","tlsEmail":"n@test.invalid"}`, "hostname", "unknown"},
		{"shadowsocks", `{"method":"2022-blake3-aes-128-gcm"}`, "method", "serverPsk"},
		{"mtproto", `{"domain":"test.invalid"}`, "", "domain"},
		{"mieru", `{"mtu":1400}`, "mtu", "unknown"},
		{"tuic", `{"serverName":"test.invalid"}`, "serverName", "unknown"},
		{"anytls", `{"serverName":"test.invalid"}`, "serverName", "unknown"},
		{"shadowtls", `{"handshake":"test.invalid","ssMethod":"2022-blake3-aes-256-gcm"}`, "handshake", "ssPassword"},
	} {
		t.Run(tc.family, func(t *testing.T) {
			var cfg map[string]any
			if err := json.Unmarshal([]byte(tc.config), &cfg); err != nil {
				t.Fatal(err)
			}
			actor, label := "admin", "operator"
			body := map[string]any{"name": prefix + tc.family, "protocol": tc.family, "config": cfg, "revisionSource": "form"}
			if tc.family == "amneziawg" {
				body["awgProtocol"] = 3
			}
			if tc.family == "xray" {
				body["engine"] = "xray"
				privateKey, publicKey, err := kernel.GenerateX25519KeyPair(base64.RawURLEncoding)
				if err != nil {
					t.Fatal("generate synthetic REALITY key pair")
				}
				cfg["realityPrivateKey"], cfg["realityPublicKey"] = privateKey, publicKey
			}
			encoded, err := json.Marshal(body)
			if err != nil {
				t.Fatal("encode request")
			}
			input, err := profileinput.Parse(encoded)
			if err != nil {
				t.Fatal("parser rejected synthetic family", tc.family, err)
			}
			p, err := w.Create(ctx, input, Metadata{ActorType: &actor, ActorName: &label})
			if err != nil {
				t.Fatal(err)
			}
			if p.ID == uuid.Nil || p.UserCount != 0 || p.BindingCount != 0 || p.CreatedAt == "" || p.UpdatedAt == "" || p.Engine != input.Engine {
				t.Fatal("new profile DTO")
			}
			var match bool
			var raw []byte
			err = pool.QueryRow(ctx, `select r.created_at=p.updated_at and r.kind='created' and r.protected_version=1 and r.source='form' and r.actor_type='admin' and r.actor_name='operator' and r.restored_from is null and p.config=$2::jsonb and exists(select from group_profiles g where g.profile_id=p.id and g.group_id=$3),r.document from profiles p join profile_revisions r on r.profile_id=p.id and r.revision=1 where p.id=$1`, p.ID, []byte(p.Config), effects.group).Scan(&match, &raw)
			if err != nil || !match {
				t.Fatal("stored config or revision metadata")
			}
			var doc struct{ Config map[string]any }
			if json.Unmarshal(raw, &doc) != nil || doc.Config == nil {
				t.Fatal("revision document")
			}
			if _, ok := doc.Config[tc.drop]; ok {
				t.Fatal("protected field in revision")
			}
			if tc.keep != "" && doc.Config[tc.keep] == nil {
				t.Fatal("operator field missing")
			}
			var saved map[string]any
			if json.Unmarshal(p.Config, &saved) != nil {
				t.Fatal("dto config")
			}
			switch tc.family {
			case "shadowsocks", "shadowtls":
				s, _ := saved[tc.drop].(string)
				buf, err := base64.StdEncoding.DecodeString(s)
				n := 16
				if tc.family == "shadowtls" {
					n = 32
				}
				if err != nil || len(buf) != n {
					t.Fatal("generated key length")
				}
			case "xray":
				if _, ok := saved["tcpUserTimeout"]; ok || saved["serviceName"] != nil || saved["path"] != "/ws" || p.EffectiveEngine != "xray" {
					t.Fatal("Xray config normalization")
				}
			case "amneziawg":
				if p.AwgProtocol == nil || *p.AwgProtocol != 3 {
					t.Fatal("lost generation")
				}
			}
		})
	}
}

func TestRollbackAndDuplicate(t *testing.T) {
	pool, e, prefix := fixture(t)
	ctx := context.Background()
	in := profileinput.Create{Name: prefix + "only", Protocol: "hysteria", Config: map[string]any{}, Enabled: true}
	for _, stage := range []string{"attach", "event"} {
		e.fail = stage
		if _, err := NewWriter(pool, e).Create(ctx, in, Metadata{}); err == nil {
			t.Fatal("expected rollback")
		}
		var n int
		if err := pool.QueryRow(ctx, "select count(*) from profiles where name=$1", in.Name).Scan(&n); err != nil || n != 0 {
			t.Fatal("partially committed")
		}
	}
	e.fail = ""
	w := NewWriter(pool, e)
	ch := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { _, err := w.Create(ctx, in, Metadata{}); ch <- err }()
	}
	a, b := <-ch, <-ch
	if a == nil {
		a, b = b, a
	}
	var taken *NameTaken
	if b != nil || !errors.As(a, &taken) {
		t.Fatal("expected one committed create and one name conflict")
	}
	in.Config["portHoppingEnd"] = 2048
	if _, err := w.Create(ctx, in, Metadata{}); !errors.As(err, &taken) {
		t.Fatal("duplicate must precede range check")
	}
	in.Name += "x"
	var issue *RangeError
	if _, err := w.Create(ctx, in, Metadata{}); !errors.As(err, &issue) || issue.Field != "portHoppingStart" {
		t.Fatal("missing start issue")
	}
}

func TestHistoryAndNormalization(t *testing.T) {
	for _, value := range []string{"https://u:p@test.invalid/file", "https://test.invalid/?key=fixture", "https://test.invalid/#fixture", "https:/user@test.invalid", "user@test.invalid"} {
		if visible("masqueradeUrl", value) {
			t.Fatal("private URL in history")
		}
	}
	if !visible("realityServerNames", []any{"test.invalid"}) || visible("obfuscation", map[string]any{"future": "fixture"}) || visible("realityServerNames", []any{1}) {
		t.Fatal("structured operator fields")
	}
	for _, s := range []string{`{"portHoppingStart":2048}`, `{"portHoppingStart":2048,"portHoppingEnd":2048}`} {
		_, err := prepare("hysteria", []byte(s))
		var re *RangeError
		if !errors.As(err, &re) || re.Field != "portHoppingEnd" {
			t.Fatal("missing end issue")
		}
	}
	for _, tc := range []struct{ protocol, key string }{{"shadowsocks", "serverPsk"}, {"shadowtls", "ssPassword"}} {
		a, err := prepare(tc.protocol, []byte(`{"`+tc.key+`":"synthetic"}`))
		if err != nil || a[tc.key] != "synthetic" {
			t.Fatal("explicit key changed")
		}
	}
	cfg, err := prepare("xray", []byte(`{"network":"grpc","serviceName":"test","host":"obsolete","tcpKeepAliveIdle":10}`))
	if err != nil || cfg["host"] != nil || cfg["serviceName"] != "test" || cfg["tcpKeepAliveIdle"] != float64(10) {
		t.Fatal("transport normalization")
	}
	if _, err := prepare("xray", []byte(strings.Repeat("!", 2))); err == nil {
		t.Fatal("invalid config")
	}
}

func TestPrepareRealityGeneratesPairAndShortIDs(t *testing.T) {
	cfg, err := prepare("xray", []byte(`{"security":"reality","realityPrivateKey":"","realityPublicKey":"","realityShortIds":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	privateKey, _ := cfg["realityPrivateKey"].(string)
	publicKey, _ := cfg["realityPublicKey"].(string)
	if privateKey == "" || publicKey == "" || privateKey == publicKey {
		t.Fatal("missing generated REALITY pair")
	}
	for _, key := range []string{privateKey, publicKey} {
		decoded, err := base64.RawURLEncoding.DecodeString(key)
		if err != nil || len(decoded) != 32 {
			t.Fatalf("invalid generated REALITY key")
		}
	}
	ids, ok := cfg["realityShortIds"].([]any)
	if !ok || len(ids) != 6 {
		t.Fatalf("generated short IDs: %#v", cfg["realityShortIds"])
	}
	for _, value := range ids {
		id, ok := value.(string)
		if !ok || !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(id) {
			t.Fatalf("invalid generated short ID")
		}
	}
}

func TestPrepareRealityGeneratedPairMatchesX25519(t *testing.T) {
	cfg, err := prepare("xray", []byte(`{"security":"reality"}`))
	if err != nil {
		t.Fatal(err)
	}
	privateKey, _ := cfg["realityPrivateKey"].(string)
	publicKey, _ := cfg["realityPublicKey"].(string)
	privateBytes, err := base64.RawURLEncoding.DecodeString(privateKey)
	if err != nil {
		t.Fatal("generated private key is not base64url")
	}
	publicBytes, err := base64.RawURLEncoding.DecodeString(publicKey)
	if err != nil {
		t.Fatal("generated public key is not base64url")
	}
	private, err := ecdh.X25519().NewPrivateKey(privateBytes)
	if err != nil {
		t.Fatal("generated private key is not X25519")
	}
	if !bytes.Equal(private.PublicKey().Bytes(), publicBytes) {
		t.Fatal("generated REALITY public key does not match private key")
	}
}

func TestPrepareRealityPreservesPairAndFillsMissingShortIDs(t *testing.T) {
	cfg, err := prepare("xray", []byte(`{"security":"reality","realityPrivateKey":"fixture-private","realityPublicKey":"fixture-public","realityShortIds":["abcd","","ef"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg["realityPrivateKey"] != "fixture-private" || cfg["realityPublicKey"] != "fixture-public" {
		t.Fatal("explicit REALITY pair changed")
	}
	ids := cfg["realityShortIds"].([]any)
	if ids[0] != "abcd" || ids[2] != "ef" {
		t.Fatal("explicit short ID changed")
	}
	if ids[1] == "" {
		t.Fatal("missing short ID was not filled")
	}
}

func TestPrepareRealityTreatsWhitespaceAsMissingForSingbox(t *testing.T) {
	body := []byte(`{"name":"fixture","protocol":"xray","engine":"singbox","config":{"subprotocol":"vless","security":"reality","network":"raw","realityServerNames":["edge.invalid"],"realityPrivateKey":" ","realityPublicKey":"\t","realityShortIds":[""]}}`)
	in, err := profileinput.Parse(body)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(in.Config)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := prepare(in.Protocol, raw)
	if err != nil {
		t.Fatal(err)
	}
	privateKey, _ := cfg["realityPrivateKey"].(string)
	publicKey, _ := cfg["realityPublicKey"].(string)
	if privateKey == "" || publicKey == "" || privateKey == " " || publicKey == "\t" {
		t.Fatal("whitespace REALITY keys were not replaced")
	}
	ids := cfg["realityShortIds"].([]any)
	if len(ids) != 1 || ids[0] == "" {
		t.Fatal("sing-box short ID was not filled")
	}
}

func TestPrepareRealityRejectsIncompletePair(t *testing.T) {
	for _, raw := range []string{
		`{"security":"reality","realityPrivateKey":"fixture-private","realityPublicKey":""}`,
		`{"security":"reality","realityPrivateKey":"","realityPublicKey":"fixture-public"}`,
		`{"security":"reality","realityPrivateKey":"fixture-private","realityPublicKey":" \t"}`,
	} {
		_, err := prepare("xray", []byte(raw))
		var pair *RangeError
		if !errors.As(err, &pair) || pair.Field != "realityPrivateKey" || !strings.Contains(pair.Message, "provided together") {
			t.Fatalf("unexpected incomplete-pair error: %v", err)
		}
		if strings.Contains(err.Error(), "fixture-private") {
			t.Fatal("private key leaked in refusal")
		}
	}
}

func TestPrepareRealityRejectsInvalidShortIDBeforeWrite(t *testing.T) {
	_, err := profileinput.Parse([]byte(`{"name":"fixture","protocol":"xray","config":{"security":"reality","realityShortIds":["not-hex"]}}`))
	var invalid *profileinput.ValidationError
	if !errors.As(err, &invalid) || len(invalid.Issues) == 0 {
		t.Fatal("invalid short ID was accepted")
	}
}

func TestPrepareNonRealityDoesNotGenerateKeys(t *testing.T) {
	cfg, err := prepare("xray", []byte(`{"security":"tls","realityPrivateKey":"","realityPublicKey":"","realityShortIds":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg["realityPrivateKey"] != "" || cfg["realityPublicKey"] != "" {
		t.Fatal("non-REALITY profile received generated keys")
	}
	if ids, ok := cfg["realityShortIds"].([]any); !ok || len(ids) != 0 {
		t.Fatal("non-REALITY profile received short IDs")
	}
}

func TestExplicitEnginesAndXraySubprotocols(t *testing.T) {
	pool, e, prefix := fixture(t)
	w := NewWriter(pool, e)
	ctx := context.Background()
	for i, tc := range []struct{ family, engine, sub string }{
		{"xray", "xray", "vless"}, {"xray", "xray", "trojan"}, {"xray", "xray", "vmess"}, {"xray", "xray", "socks"}, {"xray", "xray", "http"}, {"xray", "singbox", "vless"}, {"xray", "singbox", "trojan"},
		{"hysteria", "hysteria", ""}, {"hysteria", "singbox", ""}, {"shadowsocks", "xray", ""}, {"shadowsocks", "singbox", ""}, {"tuic", "singbox", ""}, {"anytls", "singbox", ""}, {"shadowtls", "singbox", ""},
	} {
		t.Run(tc.family+"-"+tc.engine+"-"+tc.sub, func(t *testing.T) {
			cfg := map[string]any{}
			if tc.sub != "" {
				cfg["subprotocol"] = tc.sub
				if tc.sub == "socks" || tc.sub == "http" {
					cfg["security"] = "none"
					cfg["network"] = "raw"
				}
			}
			body, err := json.Marshal(map[string]any{"name": prefix + strconv.Itoa(i), "protocol": tc.family, "engine": tc.engine, "config": cfg})
			if err != nil {
				t.Fatal(err)
			}
			in, err := profileinput.Parse(body)
			if err != nil {
				t.Fatal("parse", err)
			}
			got, err := w.Create(ctx, in, Metadata{})
			if err != nil || got.Engine == nil || *got.Engine != tc.engine || got.EffectiveEngine != tc.engine {
				t.Fatal("explicit engine", err)
			}
		})
	}
}
