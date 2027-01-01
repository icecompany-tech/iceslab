package parity_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
)

// The same public URLs must keep serving both subscribers while an operator
// checks a draft. A later committed change and restore prove snapshot freshness.
func TestTemplatePreviewIsIsolated(t *testing.T) {
	const host = "s2-edge.example.test:8443"
	const backup = "s2-spare.example.test"
	const provider = "S2fixture"
	env := map[string]string{
		"SUB_SNAPSHOT_URL": "https://127.0.0.1/snapshot", "SUB_TLS_CERT": "c", "SUB_TLS_KEY": "k", "SUB_TLS_CA": "ca",
		"SUB_HAPP_PROVIDER_ID": provider, "SUB_HAPP_NEW_HOST": host, "SUB_HAPP_FALLBACK_HOST": backup,
	}
	cfg, err := settings.SubFromEnv(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	if err != nil || cfg.HappMigration == nil {
		t.Fatal("migration fixture rejected")
	}
	withE4SubConfiguration(t, false, cfg.HappMigration, func(f productAccessOperator) {
		x := seedProductAccessFixture(t, f)
		f.exec("UPDATE nodes SET address='127.0.0.1' WHERE id=$1", x.node)
		f.exec("UPDATE hosts SET security_layer='none' WHERE binding_id=ANY($1::uuid[])", []uuid.UUID{x.bindingA, x.bindingB})
		f.exec(`UPDATE profiles p SET config='{"subprotocol":"vless","security":"none","securityLayer":"none","flow":""}'::jsonb FROM profile_node_bindings b WHERE b.profile_id=p.id AND b.id=ANY($1::uuid[])`, []uuid.UUID{x.bindingA, x.bindingB})
		f.login(t)
		const catalog = "/api/subscription-templates"
		const ua = "S2Fixture"
		const name = "S2Template"
		const frame = "proxies: null\nproxy-groups:\n  - name: S2Stable\n    type: select\nrules:\n  - MATCH,S2Stable\n"
		change := strings.ReplaceAll(frame, "S2Stable", "S2Changed")
		api := func(method, path string, body any, want int) map[string]any {
			t.Helper()
			status, response := f.request(t, true, method, path, body, f.origin)
			if status != want {
				t.Fatalf("operator HTTP got=%d want=%d", status, want)
			}
			return response
		}
		// RequireProductAccess needs a managed binding. Give A an extra port,
		// and prove B still receives only the ordinary binding.
		product := uuid.NewString()
		api("PUT", "/api/product-access/products/"+product, map[string]any{"expectedVersion": 0, "bindingIds": []string{x.bindingA.String()}}, 200)
		api("PUT", "/api/product-access/assignments/"+uuid.NewString(), map[string]any{"expectedVersion": 0, "productId": product, "userId": x.userA.String(), "denied": false, "revoked": false}, 200)
		assertProductAccessScopes(t, f, x, map[uuid.UUID][]uuid.UUID{x.userA: {x.bindingA, x.bindingB}, x.userB: {x.bindingB}})
		created := api("POST", catalog, map[string]any{"type": "mihomo", "name": name, "body": frame}, 201)
		templateID, err := uuid.Parse(mapString(created, "id"))
		if err != nil || templateID == uuid.Nil || mapInt64(created, "currentRevision") != 1 {
			t.Fatal("missing first template revision")
		}
		path := catalog + "/" + templateID.String()
		createRule := func(title, format string, priority int) string {
			body := map[string]any{"name": title, "uaPattern": "^" + ua + "$", "format": format, "priority": priority, "enabled": true}
			if format == "mihomo" {
				body["templateName"] = name
			}
			result := api("POST", "/api/srr", body, 201)
			id, err := uuid.Parse(mapString(result, "id"))
			if err != nil || id == uuid.Nil {
				t.Fatal("missing rule identity")
			}
			return id.String()
		}
		main := createRule("S2First", "mihomo", 0)
		other := createRule("S2Second", "raw", 1)
		third := createRule("S2Third", "plain", 2)
		readOrder := func() []string {
			t.Helper()
			var ids []string
			for _, row := range mapObjects(api("GET", "/api/srr", nil, 200), "rules") {
				ids = append(ids, mapString(row, "id"))
			}
			return ids
		}
		ids := readOrder()
		if len(ids) < 3 || ids[0] != main || ids[1] != other || ids[2] != third {
			t.Fatalf("unexpected initial rule order count=%d", len(ids))
		}
		originalOrder := strings.Join(ids, ",")
		type subscriber struct{ token, username, user, neighbor string }
		people := []subscriber{{user: x.userA.String(), neighbor: x.userB.String()}, {user: x.userB.String(), neighbor: x.userA.String()}}
		for i := range people {
			p := &people[i]
			if f.pool.QueryRow(f.ctx, "SELECT subscription_token, username FROM users WHERE id=$1", p.user).Scan(&p.token, &p.username) != nil || p.token == "" || p.username == "" {
				t.Fatal("read subscriber fixture")
			}
		}
		if people[0].token == people[1].token {
			t.Fatal("duplicate subscriber")
		}
		publicClient := &http.Client{
			Timeout:       f.anon.Timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
		read := func(path, accept string) ([]byte, int) {
			t.Helper()
			req, err := http.NewRequestWithContext(f.ctx, "GET", f.sub.PublicOrigin+path, nil)
			if err != nil {
				t.Fatal("build public request")
			}
			req.Header.Set("User-Agent", ua)
			req.Header.Set("Accept", accept)
			req.Header.Set("X-Hwid", "s2-device")
			req.Header.Set("X-Forwarded-Host", "s2-untrusted.example.test")
			res, err := publicClient.Do(req)
			if err != nil {
				t.Fatal("public subscription unavailable")
			}
			defer res.Body.Close()
			if res.Request.URL.String() != req.URL.String() {
				t.Fatal("public URL changed")
			}
			b, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
			if err != nil || len(b) >= 1<<20 {
				t.Fatal("public response incomplete")
			}
			return b, res.StatusCode
		}
		var stable [2][]byte
		var brand [2]string
		check := func(revision int64, marker string, await bool) {
			t.Helper()
			if strings.Join(readOrder(), ",") != originalOrder {
				t.Fatal("rule order changed")
			}
			history := api("GET", path+"/revisions", nil, 200)
			preview := api("GET", path+"/preview", nil, 200)
			if mapInt64(history, "currentRevision") != revision || int64(len(mapObjects(history, "revisions"))) != revision || mapInt64(preview, "currentRevision") != revision || !strings.Contains(mapString(preview, "rendered"), marker) {
				t.Fatal("wrong persisted document or preview")
			}
			for i, p := range people {
				escaped := url.PathEscape(p.token)
				link := "/sub/" + escaped
				deadline := time.Now().Add(12 * time.Second)
				for {
					b, status := read(link, "*/*")
					if status == 200 && bytes.Contains(b, []byte(marker)) {
						if !bytes.Contains(b, []byte(p.user)) || bytes.Contains(b, []byte(p.neighbor)) || bytes.Contains(b, []byte("dry-run-")) || bytes.Contains(b, []byte("S2Draft")) {
							t.Fatal("subscriber or preview data crossed")
						}
						if !bytes.Contains(b, []byte("port: 444")) || bytes.Contains(b, []byte("port: 443")) != (i == 0) {
							t.Fatal("public template changed port grants")
						}
						if marker == "S2Stable" {
							if stable[i] == nil {
								stable[i] = b
							} else if !bytes.Equal(stable[i], b) {
								t.Fatal("original public config changed")
							}
						}
						break
					}
					if !await || time.Now().After(deadline) {
						t.Fatalf("wrong public rule user=%d status=%d revision=%d size=%d", i, status, revision, len(b))
					}
					time.Sleep(70 * time.Millisecond)
				}
				html, status := read(link+"?lang=ru", "text/html")
				if status != 200 || !bytes.Contains(html, []byte(p.username)) || bytes.Contains(html, []byte(people[1-i].token)) || bytes.Contains(html, []byte("S2Draft")) {
					t.Fatalf("public page changed user=%d status=%d", i, status)
				}
				data, status := read("/v1/subscriptions/"+escaped+"?lang=ru", "application/json")
				var view struct {
					SubURL, BrandTitle, Lang string
					User                     struct{ Username string }
				}
				if status != 200 || json.Unmarshal(data, &view) != nil || view.User.Username != p.username || view.Lang != "ru" || view.SubURL != f.sub.PublicOrigin+link || view.BrandTitle == "" {
					t.Fatalf("public subscriber page identity user=%d status=%d", i, status)
				}
				if brand[i] == "" {
					brand[i] = view.BrandTitle
				} else if brand[i] != view.BrandTitle {
					t.Fatal("brand changed")
				}
			}
		}
		check(1, "S2Stable", true)
		draft := strings.ReplaceAll(frame, "S2Stable", "S2Draft")
		good := api("POST", catalog+"/dry-run", map[string]any{"type": "mihomo", "body": draft}, 200)
		if !strings.Contains(mapString(good, "rendered"), "S2Draft") {
			t.Fatal("draft not rendered in editor")
		}
		check(1, "S2Stable", false)
		bad := draft + "broken: ["
		for _, result := range []map[string]any{
			api("POST", catalog+"/dry-run", map[string]any{"type": "mihomo", "body": bad}, 400),
			api("PUT", path, map[string]any{"expectedCurrentRevision": 1, "body": bad}, 400),
		} {
			if mapString(result, "error") != "TEMPLATE_INVALID" {
				t.Fatal("wrong invalid template error")
			}
		}
		check(1, "S2Stable", false)
		// Valid YAML, but the public renderer requires a sequence, not a scalar.
		brokenFrame := strings.Replace(draft, "proxies: null", "proxies: wrong", 1)
		dryCode, dryBody := f.request(t, true, "POST", catalog+"/dry-run", map[string]any{"type": "mihomo", "body": brokenFrame}, f.origin)
		putCode, putBody := f.request(t, true, "PUT", path, map[string]any{"expectedCurrentRevision": 1, "body": brokenFrame}, f.origin)
		newCode, newBody := f.request(t, true, "POST", catalog, map[string]any{"type": "mihomo", "name": "S2Broken", "body": brokenFrame}, f.origin)
		if dryCode != 400 || putCode != 400 || newCode != 400 || mapString(dryBody, "error") != "TEMPLATE_INVALID" || mapString(putBody, "error") != "TEMPLATE_INVALID" || mapString(newBody, "error") != "TEMPLATE_INVALID" {
			t.Fatalf("invalid frame dry=%d update=%d create=%d", dryCode, putCode, newCode)
		}
		check(1, "S2Stable", false)
		stale := append([]string(nil), ids...)
		stale[0], stale[1] = stale[1], stale[0]
		different := append([]string(nil), ids...)
		different[0], different[2] = different[2], different[0]
		if mapString(api("PUT", "/api/srr/reorder", map[string]any{"ids": different, "expectedIds": stale}, 409), "error") != "SRR_ORDER_CONFLICT" {
			t.Fatal("missing order conflict")
		}
		check(1, "S2Stable", false)
		api("PUT", path, map[string]any{"expectedCurrentRevision": 1, "body": change}, 200)
		check(2, "S2Changed", true)
		api("POST", path+"/revisions/1/restore", map[string]any{"expectedCurrentRevision": 2}, 200)
		check(3, "S2Stable", true)

		// Both rules match this user-agent. Switch the winning rule for real
		// to rule out a false pass from a cached or hardcoded template.
		api("PUT", "/api/srr/reorder", map[string]any{"ids": stale, "expectedIds": ids}, 200)
		if strings.Join(readOrder(), ",") != strings.Join(stale, ",") {
			t.Fatal("successful reorder did not persist")
		}
		for i, p := range people {
			until := time.Now().Add(12 * time.Second)
			for {
				b, status := read("/sub/"+url.PathEscape(p.token), "*/*")
				raw := string(b)
				if status == 200 && strings.HasPrefix(raw, "vless://") && rawHasVLESSPort(raw, "444") && rawHasVLESSPort(raw, "443") == (i == 0) && strings.Contains(raw, p.user) && !strings.Contains(raw, p.neighbor) {
					break
				}
				if time.Now().After(until) {
					t.Fatalf("wrong selected rule user=%d status=%d", i, status)
				}
				time.Sleep(70 * time.Millisecond)
			}
		}
		api("PUT", "/api/srr/reorder", map[string]any{"ids": ids, "expectedIds": stale}, 200)
		check(3, "S2Stable", true)

		// All reads stay on the original loopback listener. The configured
		// address is checked as text, never followed as a redirect.
		const settings = "/api/settings"
		initial := api("GET", settings, nil, 200)
		const title = "S2PublicTitle"
		if initial["subscriptionPublicHost"] != nil || initial["subscriptionProfileTitle"] != nil {
			t.Fatal("expected clean public settings")
		}
		checkSettings := func(base string, titles [2]string) {
			t.Helper()
			for i, p := range people {
				escaped := url.PathEscape(p.token)
				link := "/sub/" + escaped
				until := time.Now().Add(12 * time.Second)
				for {
					data, status := read("/v1/subscriptions/"+escaped+"?lang=ru", "application/json")
					var v struct {
						SubURL, BrandTitle string
						User               struct{ Username string }
					}
					if status != 200 || json.Unmarshal(data, &v) != nil || v.User.Username != p.username || bytes.Contains(data, []byte(people[1-i].token)) {
						t.Fatalf("settings changed page ownership user=%d status=%d", i, status)
					}
					if v.SubURL == base+link && v.BrandTitle == titles[i] {
						break
					}
					if time.Now().After(until) {
						t.Fatalf("settings not reflected user=%d", i)
					}
					time.Sleep(70 * time.Millisecond)
				}
				b, status := read(link, "*/*")
				if status != 200 || !bytes.Equal(b, stable[i]) {
					t.Fatalf("settings changed public config user=%d", i)
				}
			}
		}
		// The old endpoint must use the same snapshot as this subscriber.
		// Neither the request authority nor an arbitrary query can pick a host.
		probeHapp := func(i int, agent, origin, requestPath, route, accept string, status int, migrate bool) {
			t.Helper()
			req, err := http.NewRequestWithContext(f.ctx, "GET", origin+requestPath, nil)
			if err != nil {
				t.Fatal("migration request")
			}
			req.Header.Set("User-Agent", agent)
			req.Header.Set("X-Hwid", "s2-device")
			req.Header.Set("X-Forwarded-Host", "s2-untrusted.example.test")
			req.Header.Set("Accept", accept)
			res, err := publicClient.Do(req)
			if err != nil {
				t.Fatal("migration response")
			}
			defer res.Body.Close()
			if res.StatusCode != status || res.Header.Get("Location") != "" {
				t.Fatalf("migration HTTP user=%d status=%d expected=%d", i, res.StatusCode, status)
			}
			for key, want := range map[string]string{"New-Url": "https://" + host + route, "Fallback-Url": "https://" + backup + route, "Providerid": provider} {
				vals := res.Header.Values(key)
				if migrate && (len(vals) != 1 || vals[0] != want) || !migrate && len(vals) != 0 {
					t.Fatalf("migration header %s user=%d expected=%t count=%d", key, i, migrate, len(vals))
				}
			}
			if migrate {
				b, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
				if err != nil || res.Header.Get("Cache-Control") != "private, no-store" || !bytes.Contains(b, []byte(people[i].user)) || bytes.Contains(b, []byte(people[1-i].user)) || !rawHasVLESSPort(string(b), "444") || rawHasVLESSPort(string(b), "443") != (i == 0) {
					t.Fatal("wrong migrated subscription scope")
				}
			}
		}
		happ := func(i int, agent, route, accept string, status int, migrate bool) {
			t.Helper()
			probeHapp(i, agent, f.sub.PublicOrigin, route, route, accept, status, migrate)
		}
		const happUA = "Happ/3.8.1"
		checkMigration := func(enabled bool) {
			t.Helper()
			for i, p := range people {
				path := "/sub/" + url.PathEscape(p.token)
				happ(i, happUA, path+"/raw?lang=ru", "*/*", 200, enabled)
				happ(i, happUA, path+"?format=raw&lang=en", "*/*", 200, enabled)
				happ(i, happUA, path+"/raw?redirect=untrusted", "*/*", 200, false)
				happ(i, "OtherHapp/1", path+"/raw", "*/*", 200, false)
				happ(i, happUA, path, "text/html", 200, false)
				happ(i, happUA, "/v1/subscriptions/"+url.PathEscape(p.token), "application/json", 200, false)
				happ(i, happUA, path+"/unknown", "*/*", 404, false)
			}
		}
		checkMigration(false)
		api("PUT", settings, map[string]any{"subscriptionPublicHost": host, "subscriptionProfileTitle": title}, 200)
		updated := [2]string{title, title}
		checkSettings("https://"+host, updated)
		checkMigration(true)
		happ(0, happUA, "/sub/s2-absent-token/raw", "*/*", 404, false)
		for _, bad := range []map[string]any{
			{"subscriptionPublicHost": "s2-invalid.example.test/path", "subscriptionProfileTitle": "S2Rejected"},
			{"subscriptionPublicHost": "s2-invalid.example.test", "subscriptionSupportUrl": "file:///invalid"},
		} {
			api("PUT", settings, bad, 400)
			current := api("GET", settings, nil, 200)
			if mapString(current, "subscriptionPublicHost") != host || mapString(current, "subscriptionProfileTitle") != title || current["subscriptionSupportUrl"] != initial["subscriptionSupportUrl"] {
				t.Fatal("rejected settings partially committed")
			}
			checkSettings("https://"+host, updated)
		}
		api("PUT", settings, map[string]any{"subscriptionPublicHost": nil, "subscriptionProfileTitle": nil}, 200)
		checkSettings(f.sub.PublicOrigin, brand)
		checkMigration(false)
		check(3, "S2Stable", false)

		// Revoke the link through the operator. A credential that was valid
		// before the new snapshot must not receive a migration destination.
		api("PUT", settings, map[string]any{"subscriptionPublicHost": host, "subscriptionProfileTitle": title}, 200)
		checkSettings("https://"+host, updated)
		checkMigration(true)
		const raw = "/raw?lang=ru"
		a := "/sub/" + url.PathEscape(people[0].token) + raw
		b := "/sub/" + url.PathEscape(people[1].token) + raw
		waitStatus := func(route string, want int) {
			t.Helper()
			until := time.Now().Add(12 * time.Second)
			for {
				_, status := read(route, "*/*")
				if status == want {
					return
				}
				if time.Now().After(until) {
					t.Fatalf("subscription HTTP got=%d want=%d", status, want)
				}
				time.Sleep(70 * time.Millisecond)
			}
		}
		var edge string
		var stopEdge func()
		alias := func(i, status int) {
			t.Helper()
			if edge == "" {
				return
			}
			short := "/" + url.PathEscape(people[i].token) + "?format=raw&protocols=xray"
			probeHapp(i, happUA, edge, short, "/sub"+short, "*/*", status, status == 200)
		}
		if opt := os.Getenv("ICESLAB_E4_HAPP_EDGE"); opt != "" {
			if opt != "1" || !legacyEdgeAllowed("product-access-token-a", x.userA, people[0].token, x.userA) ||
				!legacyEdgeAllowed("product-access-token-b", x.userB, people[1].token, x.userB) ||
				legacyEdgeAllowed(people[0].token, x.userB, people[0].token, x.userA) {
				t.Fatal("invalid synthetic edge aliases")
			}
			edge, stopEdge = startLegacyEdge(t, f.sub.Listen, []string{people[0].token, people[1].token})
			alias(0, 200)
			alias(1, 200)
			probeHapp(0, happUA, edge, "/s2-unknown", "", "*/*", 404, false)
		}
		userPath := "/api/users/" + people[0].user
		api("POST", userPath+"/revoke", nil, 200)
		waitStatus(a, 403)
		happ(0, happUA, a, "*/*", 403, false)
		happ(1, happUA, b, "*/*", 200, true)
		alias(0, 403)
		alias(1, 200)
		api("POST", userPath+"/rotate-subscription", nil, 200)
		var fresh string
		if f.pool.QueryRow(f.ctx, "SELECT subscription_token FROM users WHERE id=$1", people[0].user).Scan(&fresh) != nil || fresh == "" || fresh == people[0].token || fresh == people[1].token {
			t.Fatal("missing replacement credential")
		}
		next := "/sub/" + url.PathEscape(fresh) + raw
		waitStatus(next, 200)
		happ(0, happUA, a, "*/*", 404, false)
		happ(0, happUA, next, "*/*", 200, true)
		happ(1, happUA, b, "*/*", 200, true)
		if edge != "" {
			alias(0, 404)
			alias(1, 200)
			probeHapp(0, happUA, edge, "/"+url.PathEscape(fresh), "", "*/*", 404, false)
			t.Log("S2 Caddy migration active revoked rotated neighbor verified")
			stopEdge()
			checkIndependentCard(t, f, edge, fresh, host, x)
		} else if os.Getenv("ICESLAB_E4_T20_CARD") != "" {
			t.Fatal("T20 card requires the Caddy rehearsal")
		}
	})
}
