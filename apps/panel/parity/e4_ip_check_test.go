package parity_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"testing"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/ipchecks"
)

// TestE4IPCheckOperatorPostgres covers the declarative, observation-only IP
// check API. It deliberately uses the inventory version headers as the CAS
// source and verifies that checks never mutate subscription or pool slots.
func TestE4IPCheckOperatorPostgres(t *testing.T) {
	withE4SubscriptionRuntime(t, func(f productAccessOperator) {
		fixture := seedProductAccessFixture(t, f)

		f.exec("UPDATE users SET enabled_protocols='[\"xray\"]' WHERE id=$1", fixture.userA)
		f.exec("UPDATE nodes SET address='127.0.0.1' WHERE id=$1", fixture.node)
		f.exec("UPDATE hosts SET security_layer='none' WHERE binding_id = ANY($1::uuid[])", []uuid.UUID{fixture.bindingA, fixture.bindingB})
		f.exec(`UPDATE profiles p SET config=$1::jsonb
			FROM profile_node_bindings b WHERE p.id=b.profile_id AND b.id = ANY($2::uuid[])`,
			`{"subprotocol":"vless","security":"none","securityLayer":"none","flow":""}`,
			[]uuid.UUID{fixture.bindingA, fixture.bindingB})
		f.login(t)

		productID := uuid.New()
		f.cleanup(func() {
			f.exec("DELETE FROM panel.product_access_assignments WHERE product_id=$1", productID)
			f.exec("DELETE FROM panel.product_access_bindings WHERE product_id=$1", productID)
			f.exec("DELETE FROM panel.product_access_products WHERE product_id=$1", productID)
		})
		status, body := f.request(t, true, http.MethodPut, "/api/product-access/products/"+productID.String(), map[string]any{
			"expectedVersion": 0, "bindingIds": []string{fixture.bindingA.String()},
		}, f.origin)
		if status != http.StatusOK || mapString(body, "status") != "queued" {
			t.Fatalf("seed IP-check product: HTTP %d (%s)", status, responseError(body))
		}
		addresses := seedSharedPoolInventory(t, f, fixture.node)
		poolPath := "/api/product-access/products/" + productID.String() + "/shared-pool"
		status, body = f.request(t, true, http.MethodPut, poolPath, map[string]any{
			"action": "configure", "expectedRevision": 0, "softLimit": 50, "hardLimit": 100,
			"candidates": []map[string]any{{"addressId": addresses[0].String(), "weight": 1}},
		}, f.origin)
		if status != http.StatusOK {
			t.Fatalf("seed IP-check pool: HTTP %d (%s)", status, responseError(body))
		}
		poolRevision, _, poolAssignments := assertSharedPoolView(t, body, productID, fixture.node, 0)
		if len(poolAssignments) != 0 {
			t.Fatal("IP-check fixture unexpectedly has shared assignments")
		}

		status, beforeAccess := f.request(t, true, http.MethodGet, "/api/product-access", nil, f.origin)
		if status != http.StatusOK {
			t.Fatalf("baseline product access: HTTP %d (%s)", status, responseError(beforeAccess))
		}
		beforeAccessJSON := ipCheckJSON(t, productAccessRoot(beforeAccess))
		status, beforePool := f.request(t, true, http.MethodGet, poolPath, nil, f.origin)
		if status != http.StatusOK {
			t.Fatalf("baseline shared pool: HTTP %d (%s)", status, responseError(beforePool))
		}
		beforePoolJSON := ipCheckJSON(t, productAccessRoot(beforePool))
		if got, _, _ := assertSharedPoolView(t, beforePool, productID, fixture.node, poolRevision); got != poolRevision {
			t.Fatalf("baseline pool revision changed: got=%d want=%d", got, poolRevision)
		}

		inventoryPath := "/api/nodes/" + fixture.node.String() + "/address-inventory"
		inventoryHeaders, inventory := readIPCheckInventory(t, f, inventoryPath)
		if inventory["nodeId"] != fixture.node.String() || inventory["status"] != "ready" {
			t.Fatalf("inventory is not ready: %#v", inventory)
		}
		inventoryAddresses, ok := inventory["addresses"].([]any)
		if !ok || len(inventoryAddresses) != 2 {
			t.Fatalf("inventory addresses=%v, want two", inventory["addresses"])
		}
		for _, address := range inventoryAddresses {
			row, ok := address.(map[string]any)
			if !ok || row["state"] != "confirmed" || row["up"] != true {
				t.Fatalf("inventory address is not ready/confirmed: %#v", address)
			}
		}
		generation := inventoryHeaders.Get("X-Iceslab-Inventory-Generation")
		revision := inventoryHeaders.Get("X-Iceslab-Inventory-Revision")
		expectationVersion := inventoryHeaders.Get("X-Iceslab-Expectation-Version")
		if generation == "" || revision == "" || expectationVersion == "" {
			t.Fatalf("inventory CAS headers missing: generation=%q revision=%q expectationVersion=%q", generation, revision, expectationVersion)
		}

		checks := map[string]map[string]any{
			"e4.country.v1": {"timeoutMs": 5000, "ttlSeconds": 3600, "country": "CH"},
			"e4.nat_ip.v1":  {"timeoutMs": 7000, "ttlSeconds": 1800},
			"e4.gemini.v1":  {"timeoutMs": 9000, "ttlSeconds": 7200},
		}
		checkPath := func(address uuid.UUID, check string) string {
			return "/api/nodes/" + fixture.node.String() + "/addresses/" + address.String() + "/checks/" + check
		}
		payload := func(check string, expected int64) map[string]any {
			input := map[string]any{
				"expectedVersion": expected, "generation": generation, "revision": revision,
				"expectationVersion": expectationVersion, "timeoutMs": checks[check]["timeoutMs"], "ttlSeconds": checks[check]["ttlSeconds"],
			}
			if country, ok := checks[check]["country"]; ok {
				input["country"] = country
			}
			return input
		}

		verifyAccess := func() {
			t.Helper()
			assertProductAccessScopes(t, f, fixture, map[uuid.UUID][]uuid.UUID{fixture.userA: {fixture.bindingB}})
			awaitRawSubscription(t, f, "product-access-token-a", func(raw string) bool {
				return rawHasVLESSPort(raw, "444") && !rawHasVLESSPort(raw, "443")
			})
		}
		verifyAccess()
		watermark := riverJobMaxID(t, f.pool)
		t.Run("session_required", func(t *testing.T) {
			path := checkPath(addresses[0], "e4.country.v1")
			for _, method := range []string{http.MethodGet, http.MethodPut} {
				status, _ := f.request(t, false, method, path, nil, f.origin)
				if status != http.StatusUnauthorized {
					t.Fatalf("anonymous %s status %d", method, status)
				}
			}
			status, read := f.request(t, true, http.MethodGet, path, nil, f.origin)
			if status != http.StatusOK || len(mapObjects(read, "versions")) != 0 {
				t.Fatal("unexpected initial history")
			}
		})
		t.Run("create_all_observe_checks", func(t *testing.T) {
			for check := range checks {
				status, result := f.request(t, true, http.MethodPut, checkPath(addresses[0], check), payload(check, 0), f.origin)
				if status != http.StatusOK {
					t.Fatalf("create %s: HTTP %d (%s)", check, status, responseError(result))
				}
				assertIPCheckResponse(t, result, check, 1, checks[check]["timeoutMs"].(int), checks[check]["ttlSeconds"].(int), mapString(checks[check], "country"))
			}
		})

		t.Run("country_cas_update_and_history", func(t *testing.T) {
			definitions, err := ipchecks.ListDefinitions(f.ctx, f.pool, fixture.node.String(), addresses[0].String(), "e4.country.v1")
			if err != nil || len(definitions) != 1 || definitions[0].Version != 1 {
				t.Fatalf("country v1 definition: count=%d err=%v", len(definitions), err)
			}
			definition := definitions[0]
			now := time.Now().UTC()
			pathProof := ipchecks.PathProof{
				ObserverID: "synthetic-observer", RouteID: definition.RouteID, SourceIP: definition.SourceIP,
				DNSRouteID: definition.DNSRouteID, DNSName: "service.example", ResolvedIPs: []string{"8.8.8.8"},
				ObservedPublicIP: definition.ExpectedPublicIP, ObservedAt: now.Add(-600 * time.Millisecond),
			}
			runID := "synthetic-country-v1-run"
			run := ipchecks.Run{
				Definition: definition,
				Result: ipchecks.ScriptResult{
					RunID: runID, Ref: definition.Ref(), Status: ipchecks.StatusPass, Reason: ipchecks.ReasonPass,
					Value: "CH", StartedAt: now.Add(-time.Second), FinishedAt: now.Add(-500 * time.Millisecond),
				},
				Evidence: ipchecks.ObserverEvidence{
					Inventory: ipchecks.InventoryFence{Generation: generation, Revision: revision, ExpectationVersion: expectationVersion},
					RunID:     runID, Ref: definition.Ref(), Path: pathProof, ObservedAt: now.Add(-400 * time.Millisecond),
					Control: ipchecks.PositiveControl{
						Status: ipchecks.StatusPass, ObserverID: pathProof.ObserverID, RouteID: definition.RouteID,
						SourceIP: definition.SourceIP, DNSRouteID: definition.DNSRouteID,
						ObservedPublicIP: definition.ExpectedPublicIP, CheckedAt: now.Add(-550 * time.Millisecond),
					},
				},
				Now: now,
			}
			badFence := ipchecks.NewStore(ipchecks.InventoryFence{Generation: generation, Revision: revision + "-tampered", ExpectationVersion: expectationVersion}, 20)
			tx, err := f.pool.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = badFence.SaveRun(f.ctx, tx, run, now); err == nil || !errors.Is(err, ipchecks.ErrSourceSnapshot) {
				_ = tx.Rollback(f.ctx)
				t.Fatalf("tampered inventory fence error=%v, want ErrSourceSnapshot", err)
			}
			if err := tx.Rollback(f.ctx); err != nil {
				t.Fatal(err)
			}
			store := ipchecks.NewStore(ipchecks.InventoryFence{Generation: generation, Revision: revision, ExpectationVersion: expectationVersion}, 20)
			tx, err = f.pool.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			assessment, err := store.SaveRun(f.ctx, tx, run, now)
			if err != nil {
				_ = tx.Rollback(f.ctx)
				t.Fatalf("country v1 SaveRun: %v", err)
			}
			if err := tx.Commit(f.ctx); err != nil {
				t.Fatal(err)
			}
			if assessment.Status != ipchecks.StatusPass {
				t.Fatalf("country v1 assessment status=%q, want pass", assessment.Status)
			}

			code, _ := f.request(t, true, http.MethodPut, checkPath(addresses[1], "e4.country.v1"), payload("e4.country.v1", 0), f.origin)
			if code != http.StatusOK {
				t.Fatalf("country on second address: HTTP %d", code)
			}
			testTwoAddressEligibility(t, f, store, run, addresses[1])

			// A real A -> B -> A operator edit must not resurrect the old pass.
			readCurrent := func() (ipchecks.Assessment, error) {
				t.Helper()
				readTx, e := f.pool.Begin(f.ctx)
				if e != nil {
					t.Fatal(e)
				}
				defer func() { _ = readTx.Rollback(f.ctx) }()
				live := ipchecks.NewStore(ipchecks.InventoryFence{Generation: generation, Revision: revision, ExpectationVersion: expectationVersion}, 20)
				return live.CurrentAssessment(f.ctx, readTx, definition.Ref(), time.Now().UTC())
			}
			if current, e := readCurrent(); e != nil || current.Status != ipchecks.StatusPass {
				t.Fatalf("fresh observation missing: %v", e)
			}
			for _, expected := range []string{"9.9.9.9", ""} {
				code, _ := f.request(t, true, http.MethodPut, inventoryPath+"/"+addresses[0].String()+"/expectation", map[string]string{
					"generation": generation, "revision": revision, "expectationVersion": expectationVersion, "expectedIp": expected,
				}, f.origin)
				if code != http.StatusOK {
					t.Fatalf("expectation change: HTTP %d", code)
				}
				headers, inventoryAfterEdit := readIPCheckInventory(t, f, inventoryPath)
				wantState := "conflict"
				if expected == "" {
					wantState = "confirmed"
				}
				matched := 0
				for _, row := range mapObjects(inventoryAfterEdit, "addresses") {
					if mapString(row, "id") == definition.AddressID && mapString(row, "publicIp") == definition.ExpectedPublicIP &&
						mapString(row, "localIp") == definition.SourceIP && mapString(row, "state") == wantState && mapString(row, "expectedIp") == expected && row["up"] == true {
						matched++
					}
				}
				if matched != 1 {
					t.Fatalf("expected one unchanged address in state %s, got %d", wantState, matched)
				}
				next := headers.Get("X-Iceslab-Expectation-Version")
				if next == "" || next == expectationVersion || headers.Get("X-Iceslab-Inventory-Revision") != revision || headers.Get("X-Iceslab-Inventory-Generation") != generation {
					t.Fatal("unexpected inventory transition")
				}
				expectationVersion = next
			}
			if _, e := readCurrent(); !errors.Is(e, ipchecks.ErrSourceSnapshot) {
				t.Fatalf("old pass survived operator expectation change and clear: %v", e)
			}

			updated := payload("e4.country.v1", 1)
			updated["timeoutMs"], updated["ttlSeconds"], updated["country"] = 6000, 2400, "DE"
			status, result := f.request(t, true, http.MethodPut, checkPath(addresses[0], "e4.country.v1"), updated, f.origin)
			if status != http.StatusOK {
				t.Fatalf("country v2: HTTP %d (%s)", status, responseError(result))
			}
			assertIPCheckResponse(t, result, "e4.country.v1", 2, 6000, 2400, "DE")
			versions := mapObjects(result, "versions")
			if len(versions) != 2 || mapInt64(versions[0], "version") != 2 || mapInt64(versions[1], "version") != 1 {
				t.Fatalf("country history is not newest-first: %#v", versions)
			}
			assertExactKeys(t, versions[0], "version", "timeoutMs", "ttlSeconds", "country")
			assertExactKeys(t, versions[1], "version", "timeoutMs", "ttlSeconds", "country", "lastRun")
			lastRun, ok := versions[1]["lastRun"].(map[string]any)
			if !ok {
				t.Fatalf("country v1 lastRun=%#v", versions[1]["lastRun"])
			}
			assertExactKeys(t, lastRun, "status", "observedAt", "expiresAt", "durationMs")
			if mapString(lastRun, "status") != string(ipchecks.StatusPass) || mapInt64(lastRun, "durationMs") < 0 {
				t.Fatalf("country v1 lastRun status/timing=%#v", lastRun)
			}
			for _, field := range []string{"observedAt", "expiresAt"} {
				value := mapString(lastRun, field)
				parsed, parseErr := time.Parse(time.RFC3339, value)
				if parseErr != nil || parsed.Location() != time.UTC || !strings.HasSuffix(value, "Z") {
					t.Fatalf("country v1 lastRun %s=%q is not RFC3339 UTC", field, value)
				}
			}
			status, result = f.request(t, true, http.MethodGet, checkPath(addresses[0], "e4.country.v1"), nil, f.origin)
			if status != http.StatusOK {
				t.Fatalf("country GET history: HTTP %d (%s)", status, responseError(result))
			}
			assertIPCheckResponse(t, result, "e4.country.v1", 2, 6000, 2400, "DE")
			versions = mapObjects(result, "versions")
			if _, exists := versions[0]["lastRun"]; exists {
				t.Fatal("country v2 unexpectedly exposes lastRun")
			}
			if _, exists := versions[1]["lastRun"]; !exists {
				t.Fatal("country v1 lastRun disappeared on GET")
			}
			stale := payload("e4.country.v1", 1)
			status, result = f.request(t, true, http.MethodPut, checkPath(addresses[0], "e4.country.v1"), stale, f.origin)
			if status != http.StatusConflict || responseError(result) != "IP_CHECK_CHANGED" {
				t.Fatalf("stale country PUT: HTTP %d (%s), want 409 IP_CHECK_CHANGED", status, responseError(result))
			}
		})

		t.Run("origin_and_strict_payload_rejections", func(t *testing.T) {
			status, result := f.request(t, true, http.MethodPut, checkPath(addresses[0], "e4.nat_ip.v1"), payload("e4.nat_ip.v1", 0), "https://foreign.invalid")
			if status != http.StatusForbidden {
				t.Fatalf("foreign-origin IP check PUT: HTTP %d (%s), want 403", status, responseError(result))
			}
			extra := payload("e4.nat_ip.v1", 0)
			extra["script"] = "curl https://example.invalid"
			status, result = f.request(t, true, http.MethodPut, checkPath(addresses[0], "e4.nat_ip.v1"), extra, f.origin)
			if status != http.StatusBadRequest || responseError(result) != "INVALID_IP_CHECK" {
				t.Fatalf("script payload: HTTP %d (%s), want 400 INVALID_IP_CHECK", status, responseError(result))
			}
			badCountry := payload("e4.country.v1", 0)
			badCountry["country"] = "USA"
			status, result = f.request(t, true, http.MethodPut, checkPath(addresses[0], "e4.country.v1"), badCountry, f.origin)
			if status != http.StatusBadRequest || responseError(result) != "INVALID_IP_CHECK" {
				t.Fatalf("invalid country payload: HTTP %d (%s), want 400 INVALID_IP_CHECK", status, responseError(result))
			}
		})

		t.Run("audit_failure_rolls_back_definition", func(t *testing.T) {
			var total, valid int
			if err := f.pool.QueryRow(f.ctx, `SELECT count(*),count(*) FILTER (WHERE detail = jsonb_build_object('mode','observe','check',detail->>'check','version',(detail->>'version')::int) AND detail->>'check' IN ('e4.country.v1','e4.gemini.v1','e4.nat_ip.v1')) FROM admin_audit_events WHERE action='node.ipCheck.version' AND target_id=$1`, fixture.node).Scan(&total, &valid); err != nil || total != 5 || valid != 5 {
				t.Fatalf("unexpected observation audit total=%d validated=%d error=%v", total, valid, err)
			}
			f.exec("ALTER TABLE admin_audit_events ADD CONSTRAINT e4_reject_ip_check CHECK (action <> 'node.ipCheck.version') NOT VALID")
			defer f.exec("ALTER TABLE admin_audit_events DROP CONSTRAINT e4_reject_ip_check")
			path := checkPath(addresses[0], "e4.country.v1")
			status, _ := f.request(t, true, http.MethodPut, path, payload("e4.country.v1", 2), f.origin)
			if status != http.StatusInternalServerError {
				t.Fatalf("audit rejection status %d", status)
			}
			status, read := f.request(t, true, http.MethodGet, path, nil, f.origin)
			if status != http.StatusOK || len(mapObjects(read, "versions")) != 2 {
				t.Fatal("unexpected write despite audit failure")
			}
			assertIPCheckResponse(t, read, "e4.country.v1", 2, 6000, 2400, "DE")
		})

		t.Run("detached_and_unknown_address_errors", func(t *testing.T) {
			// Replace the snapshot through the real inventory writer: the old
			// generation/revision must not be accepted for a detached address.
			saveRecoveryInventory(t, f, fixture.node, addresses[1].String(), "10.77.0.12")
			status, result := f.request(t, true, http.MethodPut, checkPath(addresses[0], "e4.country.v1"), payload("e4.country.v1", 2), f.origin)
			if status != http.StatusConflict || responseError(result) != "IP_CHECK_CHANGED" {
				t.Fatalf("detached address PUT: HTTP %d (%s), want 409 IP_CHECK_CHANGED", status, responseError(result))
			}
			freshHeaders, _ := readIPCheckInventory(t, f, inventoryPath)
			unknown := uuid.New()
			unknownPayload := map[string]any{
				"expectedVersion": 0, "generation": freshHeaders.Get("X-Iceslab-Inventory-Generation"), "revision": freshHeaders.Get("X-Iceslab-Inventory-Revision"),
				"expectationVersion": freshHeaders.Get("X-Iceslab-Expectation-Version"), "timeoutMs": 5000, "ttlSeconds": 3600,
			}
			status, result = f.request(t, true, http.MethodPut, checkPath(unknown, "e4.nat_ip.v1"), unknownPayload, f.origin)
			if status != http.StatusNotFound || responseError(result) != "IP_CHECK_ADDRESS_NOT_FOUND" {
				t.Fatalf("unknown address PUT: HTTP %d (%s), want 404 IP_CHECK_ADDRESS_NOT_FOUND", status, responseError(result))
			}
			seedSharedPoolInventory(t, f, fixture.node)
		})

		verifyAccess()
		if len(riverUsersSince(t, f.pool, watermark)) != 0 {
			t.Fatal("observation created a user delivery job")
		}
		status, afterAccess := f.request(t, true, http.MethodGet, "/api/product-access", nil, f.origin)
		if status != http.StatusOK {
			t.Fatalf("final product access: HTTP %d (%s)", status, responseError(afterAccess))
		}
		if !bytes.Equal(beforeAccessJSON, ipCheckJSON(t, productAccessRoot(afterAccess))) {
			t.Fatal("IP checks changed subscription/product-access state")
		}
		status, afterPool := f.request(t, true, http.MethodGet, poolPath, nil, f.origin)
		if status != http.StatusOK {
			t.Fatalf("final shared pool: HTTP %d (%s)", status, responseError(afterPool))
		}
		if !bytes.Equal(beforePoolJSON, ipCheckJSON(t, productAccessRoot(afterPool))) {
			t.Fatal("IP checks changed shared-pool slot state")
		}
	})
}

func readIPCheckInventory(t *testing.T, f productAccessOperator, path string) (http.Header, map[string]any) {
	t.Helper()
	req, err := http.NewRequestWithContext(f.ctx, http.MethodGet, f.origin+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", f.origin)
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("inventory GET: HTTP %d", resp.StatusCode)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	return resp.Header.Clone(), body
}

func assertIPCheckResponse(t *testing.T, body map[string]any, check string, version int64, timeoutMs, ttlSeconds int, country string) {
	t.Helper()
	assertExactKeys(t, body, "check", "mode", "versions")
	if mapString(body, "check") != check || mapString(body, "mode") != "observe" {
		t.Fatalf("IP-check response identity: %#v", body)
	}
	versions := mapObjects(body, "versions")
	if len(versions) == 0 || mapInt64(versions[0], "version") != version || mapInt64(versions[0], "timeoutMs") != int64(timeoutMs) || mapInt64(versions[0], "ttlSeconds") != int64(ttlSeconds) {
		t.Fatalf("IP-check version mismatch: %#v", versions)
	}
	if country != "" && mapString(versions[0], "country") != country {
		t.Fatalf("IP-check country=%q want=%q", mapString(versions[0], "country"), country)
	}
}

func ipCheckJSON(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

// Only the test supplies an approved policy. Saving a template must not
// publish it to the shared pool or modify any operator-managed assignment.
func testTwoAddressEligibility(t *testing.T, f productAccessOperator, store *ipchecks.Store, first ipchecks.Run, other uuid.UUID) {
	t.Helper()
	ctx := f.ctx
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	defs, err := ipchecks.ListDefinitions(ctx, tx, first.Definition.NodeID, other.String(), first.Definition.Check)
	if err != nil || len(defs) != 1 {
		t.Fatal("missing second observation definition")
	}
	d := defs[0]
	if d.SourceIP == first.Definition.SourceIP || d.ExpectedPublicIP == first.Definition.ExpectedPublicIP {
		t.Fatal("fixture lacks distinct addresses")
	}
	fail := first
	fail.Definition = d
	fail.Result.RunID, fail.Evidence.RunID = "country-second", "country-second"
	fail.Result.Status, fail.Result.Reason, fail.Result.Value = ipchecks.StatusFail, ipchecks.ReasonFailed, "DE"
	fail.Result.Ref, fail.Evidence.Ref = d.Ref(), d.Ref()
	path, ctrl := &fail.Evidence.Path, &fail.Evidence.Control
	path.SourceIP, ctrl.SourceIP = d.SourceIP, d.SourceIP
	path.ObservedPublicIP, ctrl.ObservedPublicIP = d.ExpectedPublicIP, d.ExpectedPublicIP
	path.RouteID, ctrl.RouteID = d.RouteID, d.RouteID
	path.DNSRouteID, ctrl.DNSRouteID = d.DNSRouteID, d.DNSRouteID
	if result, e := store.SaveRun(ctx, tx, fail, time.Now().UTC()); e != nil || result.Status != ipchecks.StatusFail {
		t.Fatalf("expected controlled failure: %v", e)
	}
	requirements := make(map[string]ipchecks.AddressCheckRequirement)
	observations := make(map[ipchecks.CheckRef]ipchecks.Assessment)
	var candidates []ipchecks.AddressAssignmentCandidate
	for _, def := range []ipchecks.VersionedDefinition{d, first.Definition} {
		ref := def.Ref()
		current, e := store.CurrentAssessment(ctx, tx, ref, time.Now().UTC())
		if e != nil {
			t.Fatal(e)
		}
		observations[ref] = current
		requirements[def.AddressID] = ipchecks.AddressCheckRequirement{
			Requirement: ipchecks.Requirement{Mandatory: true, Ref: ref, MaxAge: time.Minute}, Published: true, LocalIP: def.SourceIP, PublicIP: def.ExpectedPublicIP,
		}
		candidates = append(candidates, ipchecks.AddressAssignmentCandidate{AssignmentCandidate: ipchecks.AssignmentCandidate{ID: def.AddressID}, Ref: ref, LocalIP: def.SourceIP, PublicIP: def.ExpectedPublicIP})
	}
	eligible, e := ipchecks.FilterNewAddressAssignments(candidates, requirements, observations, time.Now().UTC())
	if e != nil || len(eligible) != 1 || eligible[0].ID != first.Definition.AddressID {
		t.Fatal("wrong address passed the mandatory country requirement")
	}
	id := eligible[0].ID
	allocator, e := exitrights.NewAllocator([]exitrights.Candidate{{ID: id, PoolID: "trial", Scope: exitrights.ScopeShared, NodeID: d.NodeID,
		PublicIP: requirements[id].PublicIP, Weight: 1, Capacity: 1, Confirmed: true, Healthy: true, State: exitrights.AddressConfirmed}})
	if e != nil {
		t.Fatal(e)
	}
	assigned, e := allocator.Assign(exitrights.Request{PoolID: "trial", UserID: "test-user", Product: "regional", ACL: exitrights.ACL{BaseProducts: map[string]bool{"regional": true}}})
	if e != nil || assigned.CandidateID != id || assigned.PublicIP != first.Definition.ExpectedPublicIP {
		t.Fatal("trial allocated the wrong exit")
	}
	delete(observations, first.Definition.Ref())
	eligible, e = ipchecks.FilterNewAddressAssignments(candidates, requirements, observations, time.Now().UTC())
	if e != nil || len(eligible) != 0 {
		t.Fatal("missing pass silently switched to the failed address")
	}
}
