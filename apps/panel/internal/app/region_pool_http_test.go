package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades"
)

const regionOrigin = "https://operator.invalid"

func regionalRequest(c cascades.RegionPoolChange, digest string) *http.Request {
	body := map[string]string{"mode": "preview", "action": "add", "directionId": c.DirectionID.String(), "nodeId": c.NodeID.String(), "regionId": c.RegionID.String()}
	if c.Remove {
		body["action"] = "remove"
	}
	if digest != "" {
		body["mode"] = "apply"
		body["expectedDigest"] = digest
	}
	data, _ := json.Marshal(body)
	r := httptest.NewRequest(http.MethodPost, strings.Replace(regionalPath, "{id}", c.CascadeID.String(), 1), bytes.NewReader(data))
	r.AddCookie(&http.Cookie{Name: "iceslab_auth", Value: "fixture"})
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", regionOrigin)
	return r
}

func regionalHTTP(t *testing.T, ctx context.Context, db *pgxpool.Pool, effects hostDependencies, actor uuid.UUID, label string) func(cascades.RegionPoolChange, string, int, int) *regionalPreview {
	t.Helper()
	mux := http.NewServeMux()
	refresh := 0
	parts := Parts{Auth: releaseAccessVerifier{p: kernel.Principal{AdminID: actor.String(), AdminLabel: label, Role: "admin"}}, refreshSubscriptions: func() { refresh++ }}
	registerRegionalPool(humago.New(mux, apiConfig("test")), parts, db, effects, regionOrigin, kernel.SystemClock{})
	return func(c cascades.RegionPoolChange, digest string, want, count int) *regionalPreview {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, regionalRequest(c, digest).WithContext(ctx))
		if rec.Code != want || refresh != count || rec.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("regional HTTP %d, refreshes %d, want %d and %d", rec.Code, refresh, want, count)
		}
		var events int
		if err := db.QueryRow(ctx, `SELECT count(*) FROM admin_audit_events WHERE action='cascade.update' AND target_id=$1 AND actor_id=$2 AND outcome='ok'`, c.CascadeID, actor).Scan(&events); err != nil || events != count {
			t.Fatalf("expected %d audit entries, got %d: %v", count, events, err)
		}
		if want != 200 {
			if bytes.Contains(rec.Body.Bytes(), []byte(c.NodeID.String())) || bytes.Contains(rec.Body.Bytes(), []byte("digest")) {
				t.Fatal("regional error leaked a proposal")
			}
			return nil
		}
		fields, ok := strictOperatorFields(rec.Body.Bytes(), 6)
		var out regionalPreview
		if !ok || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatal("invalid regional response")
		}
		if digest != "" {
			if len(fields) != 1 || out.Status != "queued" {
				t.Fatal("expected only queued status")
			}
		} else if len(fields) != 6 || out.Status != "preview" || !regionDigestPattern.MatchString(out.Digest) {
			t.Fatal("incomplete regional preview")
		}
		return &out
	}
}

func matchRegionalPreview(t *testing.T, got *regionalPreview, want cascades.RegionPoolPlan) {
	t.Helper()
	if got.Digest != want.Digest || got.Tag != want.Tag || !slices.Equal(got.Before, want.Before) || !slices.Equal(got.After, want.After) || !slices.Equal(got.SyncNodes, want.SyncNodes) {
		t.Fatal("operator proposal does not match the locked plan")
	}
}

func TestRegionalOperatorBoundaries(t *testing.T) {
	c := cascades.RegionPoolChange{CascadeID: uuid.New(), DirectionID: uuid.New(), NodeID: uuid.New(), RegionID: uuid.New()}
	for _, name := range []string{"operator", "token", "authorization", "missing cookie", "origin", "double origin", "query", "media", "bad digest", "uppercase id"} {
		principal := kernel.Principal{AdminID: uuid.NewString(), AdminLabel: "fixture", Role: "admin"}
		digest := strings.Repeat("a", 64)
		if name == "bad digest" {
			digest = strings.ToUpper(digest)
		}
		r := regionalRequest(c, digest)
		want := 403
		switch name {
		case "operator":
			principal.Role = "operator"
		case "token":
			principal.Token = &kernel.TokenGrant{Scopes: []string{"*"}}
		case "authorization":
			r.Header.Set("Authorization", "Bearer fixture")
		case "missing cookie":
			r.Header.Del("Cookie")
		case "origin":
			r.Header.Set("Origin", "https://foreign.invalid")
		case "double origin":
			r.Header.Add("Origin", regionOrigin)
		case "query":
			r.URL.RawQuery = "mode=apply"
			want = 400
		case "media":
			r.Header.Set("Content-Type", "text/plain")
			want = 415
		case "bad digest":
			want = 400
		case "uppercase id":
			r.URL.Path = strings.Replace(regionalPath, "{id}", "AAAA0000-0000-4000-8000-000000000001", 1)
			want = 400
		}
		mux := http.NewServeMux()
		registerRegionalPool(humago.New(mux, apiConfig("test")), Parts{Auth: releaseAccessVerifier{p: principal}}, nil, nil, regionOrigin, kernel.SystemClock{})
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		if rec.Code != want || rec.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("%s: status %d, want %d with no-store", name, rec.Code, want)
		}
	}

	raw := `{"mode":"preview","action":"add","directionId":"` + c.DirectionID.String() + `","regionId":"` + c.RegionID.String() + `","nodeId":"` + c.NodeID.String() + `"}`
	for _, bad := range []string{
		raw + "{}", raw[:len(raw)-1] + `,"mode":"preview"}`, raw[:len(raw)-1] + `,"expectedDigest":null}`,
		raw[:len(raw)-1] + `,"expectedDigest":"` + strings.Repeat("a", 64) + `"}`,
		strings.Replace(raw, "preview", "apply", 1), strings.Replace(raw, "add", "auto", 1),
		strings.Replace(raw, "action", "Action", 1), strings.Replace(raw, c.NodeID.String(), uuid.Nil.String(), 1),
	} {
		if _, _, ok := parseRegionalChange(&productAccessInput{ID: c.CascadeID.String(), RawBody: []byte(bad)}); ok {
			t.Fatal("invalid regional body accepted")
		}
	}
}
