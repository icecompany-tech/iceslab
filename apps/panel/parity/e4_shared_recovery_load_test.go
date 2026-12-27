package parity_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

// TestE4SharedRecoveryLoadPostgres exercises a real operator API recovery with
// one large failed shared address. The first batch moves 25 of 75 assignments;
// the next read-only preview must contain exactly the remaining 50.
func TestE4SharedRecoveryLoadPostgres(t *testing.T) {
	withProductAccessOperator(t, func(f productAccessOperator) {
		fixture := seedProductAccessFixture(t, f)
		moveE4BindingBToSeparateNode(t, f, fixture)
		f.exec("UPDATE users SET enabled_protocols='[\"xray\"]' WHERE id=$1", fixture.userA)
		f.exec("UPDATE nodes SET address='127.0.0.1', cores=$1::jsonb WHERE id=$2", `{"personalSourceV1":true,"sharedSourceV1":true}`, fixture.node)
		f.exec("UPDATE hosts SET security_layer='none' WHERE binding_id=$1", fixture.bindingA)
		f.login(t)

		const userCount = 75
		users := make([]uuid.UUID, userCount)
		shortIDs := make([]string, userCount)
		usernames := make([]string, userCount)
		assignmentIDs := make([]uuid.UUID, userCount)
		for i := range users {
			users[i] = uuid.New()
			shortIDs[i] = "rl-" + users[i].String()[:13]
			usernames[i] = "recovery-load-user-" + users[i].String()[:8]
			assignmentIDs[i] = uuid.New()
		}
		f.cleanup(func() {
			ctx := context.Background()
			_, _ = f.pool.Exec(ctx, "DELETE FROM panel.product_access_assignments WHERE id=ANY($1::uuid[])", assignmentIDs)
			_, _ = f.pool.Exec(ctx, "DELETE FROM group_members WHERE group_id=$1 AND user_id=ANY($2::uuid[])", fixture.group, users)
			_, _ = f.pool.Exec(ctx, "DELETE FROM users WHERE id=ANY($1::uuid[])", users)
		})
		f.exec(`INSERT INTO users(id,short_id,username,status,subscription_token,hysteria_password,
			amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,enabled_protocols,updated_at)
			SELECT id,short_id,username,'active',short_id||'-token','fixture-hy','fixture-wg-private',
			'fixture-wg-public','fixture-naive',id,'["xray"]'::jsonb,now()
			FROM unnest($1::uuid[],$2::text[],$3::text[]) AS bulk(id,short_id,username)`, users, shortIDs, usernames)
		f.exec("INSERT INTO group_members(group_id,user_id) SELECT $1,user_id FROM unnest($2::uuid[]) AS bulk(user_id)", fixture.group, users)

		productID := uuid.New()
		f.cleanup(func() {
			ctx := context.Background()
			_, _ = f.pool.Exec(ctx, "DELETE FROM panel.product_access_assignments WHERE product_id=$1", productID)
			_, _ = f.pool.Exec(ctx, "DELETE FROM panel.product_access_bindings WHERE product_id=$1", productID)
			_, _ = f.pool.Exec(ctx, "DELETE FROM panel.product_access_products WHERE product_id=$1", productID)
		})
		status, body := f.request(t, true, http.MethodPut, "/api/product-access/products/"+productID.String(), map[string]any{
			"expectedVersion": 0, "bindingIds": []string{fixture.bindingA.String()},
		}, f.origin)
		if status != http.StatusOK || mapString(body, "status") != "queued" {
			t.Fatalf("create load product: HTTP %d (%s)", status, responseError(body))
		}
		// Seed rights through the store so bulk setup does not exhaust the
		// operator rate limit before the API requests under measurement.
		seedGrants := func(rev int64, address string) {
			ctx := t.Context()
			tx, err := f.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			for i, user := range users {
				a := productaccess.Assignment{ID: assignmentIDs[i], ProductID: productID, UserID: user}
				var expected int64
				if rev > 0 {
					expected = 1
					proof := exitrights.SharedProof{SquadID: fixture.group, Source: exitrights.PersonalSource{AddressID: address, PublicIP: "1.1.1.1"}}
					a.LeaseID = membership.SharedTicket(a, fixture.bindingA, fixture.node, proof, rev)
					a.LeaseVersion = rev
				}
				if _, err = productaccess.WriteAssignment(ctx, tx, a, expected); err != nil {
					t.Fatal(err)
				}
			}
			if err = tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		}
		seedGrants(0, "")

		addresses := seedSharedPoolInventory(t, f, fixture.node)
		failedAddress, targetAddress := addresses[0], addresses[1]
		poolPath := "/api/product-access/products/" + productID.String() + "/shared-pool"
		recoveryPath := poolPath + "/recovery"
		status, body = f.request(t, true, http.MethodPut, poolPath, map[string]any{
			"action": "configure", "expectedRevision": 0, "softLimit": 1, "hardLimit": 100,
			"candidates": []map[string]any{{"addressId": failedAddress.String(), "weight": 1}},
		}, f.origin)
		if status != http.StatusOK {
			t.Fatalf("configure failed-only load pool: HTTP %d (%s)", status, responseError(body))
		}
		revision, _, assignments := assertSharedPoolView(t, body, productID, fixture.node, 0)
		if len(assignments) != 0 {
			t.Fatalf("load pool unexpectedly had %d assignments before bulk allocation", len(assignments))
		}
		for i, user := range users {
			status, body = f.request(t, true, http.MethodPut, poolPath, map[string]any{
				"action": "assign", "expectedRevision": revision, "userId": user.String(), "squadId": fixture.group.String(),
			}, f.origin)
			if status != http.StatusOK {
				t.Fatalf("assign load user %d: HTTP %d (%s)", i, status, responseError(body))
			}
			revision, _, assignments = assertSharedPoolView(t, body, productID, fixture.node, revision)
			if len(assignments) != i+1 {
				t.Fatalf("bulk assignment count=%d want=%d", len(assignments), i+1)
			}
		}
		for _, assignment := range assignments {
			if mapString(assignment, "addressId") != failedAddress.String() {
				t.Fatalf("bulk fixture assigned user to %s, want failed address %s", mapString(assignment, "addressId"), failedAddress)
			}
		}

		// Add the healthy destination after all users are on the failed address.
		status, body = f.request(t, true, http.MethodPut, poolPath, map[string]any{
			"action": "configure", "expectedRevision": revision, "softLimit": 1, "hardLimit": 100,
			"candidates": []map[string]any{{"addressId": failedAddress.String(), "weight": 1}, {"addressId": targetAddress.String(), "weight": 1}},
		}, f.origin)
		if status != http.StatusOK {
			t.Fatalf("add healthy recovery destination: HTTP %d (%s)", status, responseError(body))
		}
		revision, _, assignments = assertSharedPoolView(t, body, productID, fixture.node, revision)
		if len(assignments) != userCount {
			t.Fatalf("adding destination changed assignments: got=%d want=%d", len(assignments), userCount)
		}

		// Exercise ticket rotation for every moved user.
		seedGrants(revision, failedAddress.String())
		// Keep only the healthy destination in the fresh inventory. This models
		// one entirely missing address without mutating candidate state directly.
		saveRecoveryInventory(t, f, fixture.node, targetAddress.String(), "10.77.0.12")
		// The recovery handler owns a 15 s budget. Only this load scenario
		// waits for its actual response, including an explicit server timeout.
		f.client = &http.Client{Jar: f.client.Jar, Transport: f.client.Transport, Timeout: 17 * time.Second}
		started := time.Now()
		status, preview := f.request(t, true, http.MethodPost, recoveryPath, map[string]any{
			"action": "preview", "expectedRevision": revision, "failedAddressId": failedAddress.String(),
		}, f.origin)
		previewElapsed := time.Since(started)
		if status != http.StatusOK {
			t.Fatalf("load recovery preview: HTTP %d (%s)", status, responseError(preview))
		}
		t.Logf("preview_http_duration=%s users=%d", previewElapsed, userCount)
		assertExactKeys(t, preview, "revision", "digest", "moves")
		if mapInt64(preview, "revision") != revision || len(mapString(preview, "digest")) != 64 {
			t.Fatalf("load preview revision/digest mismatch: %#v", preview)
		}
		moves := mapObjects(preview, "moves")
		if len(moves) != userCount {
			t.Fatalf("load preview moves=%d want=%d", len(moves), userCount)
		}
		assertLoadRecoveryMoves(t, moves, users, failedAddress.String(), targetAddress.String())

		started = time.Now()
		status, committed := f.request(t, true, http.MethodPost, recoveryPath, map[string]any{
			"action": "commit", "expectedRevision": revision, "failedAddressId": failedAddress.String(),
			"digest": mapString(preview, "digest"), "batchSize": 25,
		}, f.origin)
		commitElapsed := time.Since(started)
		if status != http.StatusOK {
			t.Fatalf("load recovery commit: HTTP %d (%s)", status, responseError(committed))
		}
		t.Logf("commit_http_duration=%s batch=%d", commitElapsed, 25)
		assertExactKeys(t, committed, "revision", "digest", "moves")
		if mapString(committed, "digest") != mapString(preview, "digest") {
			t.Fatalf("commit digest changed: preview=%s commit=%s", mapString(preview, "digest"), mapString(committed, "digest"))
		}
		committedMoves := mapObjects(committed, "moves")
		if len(committedMoves) != 25 {
			t.Fatalf("commit moves=%d want=25", len(committedMoves))
		}
		assertLoadRecoveryMoves(t, committedMoves, users, failedAddress.String(), targetAddress.String())
		newRevision := mapInt64(committed, "revision")
		if newRevision <= revision {
			t.Fatalf("commit revision did not advance: old=%d new=%d", revision, newRevision)
		}

		_, _, assignments = readRecoveryPool(t, f, poolPath, productID, fixture.node)
		failedUsers, targetUsers := make(map[string]bool), make(map[string]bool)
		for _, assignment := range assignments {
			switch mapString(assignment, "addressId") {
			case failedAddress.String():
				failedUsers[mapString(assignment, "userId")] = true
			case targetAddress.String():
				targetUsers[mapString(assignment, "userId")] = true
			default:
				t.Fatalf("unexpected address after first batch: %#v", assignment)
			}
		}
		if len(failedUsers) != 50 || len(targetUsers) != 25 || len(assignments) != userCount {
			t.Fatalf("first batch distribution failed=%d target=%d total=%d want 50/25/75", len(failedUsers), len(targetUsers), len(assignments))
		}

		started = time.Now()
		status, nextPreview := f.request(t, true, http.MethodPost, recoveryPath, map[string]any{
			"action": "preview", "expectedRevision": newRevision, "failedAddressId": failedAddress.String(),
		}, f.origin)
		nextPreviewElapsed := time.Since(started)
		if status != http.StatusOK {
			t.Fatalf("remaining recovery preview: HTTP %d (%s)", status, responseError(nextPreview))
		}
		t.Logf("next_preview_http_duration=%s remaining=%d", nextPreviewElapsed, len(mapObjects(nextPreview, "moves")))
		assertExactKeys(t, nextPreview, "revision", "digest", "moves")
		nextMoves := mapObjects(nextPreview, "moves")
		if len(nextMoves) != 50 {
			t.Fatalf("remaining preview moves=%d want=50", len(nextMoves))
		}
		assertLoadRecoveryMoves(t, nextMoves, users, failedAddress.String(), targetAddress.String())
		for _, move := range nextMoves {
			if !failedUsers[mapString(move, "userId")] {
				t.Fatalf("remaining preview touched a moved user: %#v", move)
			}
		}
		checkTickets := func() {
			t.Helper()
			policy, err := productaccess.Load(f.ctx, f.pool)
			if err != nil {
				t.Fatal(err)
			}
			count := 0
			for _, a := range policy.Assignments {
				if a.ProductID != productID {
					continue
				}
				count++
				moved := targetUsers[a.UserID.String()]
				version, rev, address, public := int64(2), revision, failedAddress, "1.1.1.1"
				if moved {
					version, rev, address, public = 3, newRevision, targetAddress, "8.8.8.8"
				}
				proof := exitrights.SharedProof{SquadID: fixture.group, Source: exitrights.PersonalSource{AddressID: address.String(), PublicIP: public}}
				if a.Version != version || a.LeaseVersion != rev || a.LeaseID != membership.SharedTicket(a, fixture.bindingA, fixture.node, proof, rev) {
					t.Fatal("ticket out of sync with reserved slot")
				}
			}
			if count != userCount {
				t.Fatal("lost grants")
			}
		}
		checkTickets()
		second := map[string]any{"action": "commit", "expectedRevision": newRevision, "failedAddressId": failedAddress.String(), "digest": mapString(nextPreview, "digest"), "batchSize": 25}
		status, early := f.request(t, true, http.MethodPost, recoveryPath, second, f.origin)
		if status != http.StatusConflict || responseError(early) != "SHARED_POOL_CHANGED" {
			t.Fatalf("premature batch: %d (%s)", status, responseError(early))
		}
		checkTickets()
		// PostgreSQL owns the deadline. A VM can adjust wall time while the
		// Go monotonic timer advances. Never reset the persisted deadline.
		waitCtx, stop := context.WithTimeout(f.ctx, 50*time.Second)
		defer stop()
		started = time.Now()
		for {
			var elapsed bool
			if err := f.pool.QueryRow(waitCtx, `SELECT clock_timestamp() >= next_batch_at FROM panel.shared_exit_pools WHERE pool_id=$1 AND revision=$2`, exitrights.SharedXrayPoolID(productID), newRevision).Scan(&elapsed); err != nil {
				t.Fatal(err)
			}
			if elapsed {
				break
			}
			select {
			case <-waitCtx.Done():
				t.Fatal("stand expired before cooldown")
			case <-time.After(250 * time.Millisecond):
			}
		}
		t.Logf("database_cooldown_wait=%s", time.Since(started))
		status, later := f.request(t, true, http.MethodPost, recoveryPath, second, f.origin)
		if status != http.StatusOK || len(mapObjects(later, "moves")) != 25 {
			t.Fatalf("second batch after cooldown: %d (%s)", status, responseError(later))
		}
		for _, move := range mapObjects(later, "moves") {
			if !failedUsers[mapString(move, "userId")] {
				t.Fatal("second batch touched an already moved user")
			}
		}
	})
}

func assertLoadRecoveryMoves(t *testing.T, moves []map[string]any, users []uuid.UUID, from, to string) {
	t.Helper()
	allowed := make(map[string]bool, len(users))
	for _, user := range users {
		allowed[user.String()] = true
	}
	seen := make(map[string]bool, len(moves))
	for _, move := range moves {
		assertExactKeys(t, move, "userId", "fromAddressId", "toAddressId")
		user := mapString(move, "userId")
		if !allowed[user] || seen[user] || mapString(move, "fromAddressId") != from || mapString(move, "toAddressId") != to {
			t.Fatalf("invalid or duplicate load move: %#v", move)
		}
		seen[user] = true
	}
}
