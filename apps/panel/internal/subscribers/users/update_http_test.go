package users

import (
	stdbytes "bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

const updateID = "AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA"

type captureUpdate struct {
	id    uuid.UUID
	edit  UpdateUserInput
	calls int
	err   error
}

func (w *captureUpdate) UpdateUser(_ context.Context, id uuid.UUID, in UpdateUserInput) (User, error) {
	w.calls++
	w.id, w.edit = id, in
	return User{ID: id, Username: "saved"}, w.err
}

func updateRequest(t *testing.T, w *captureUpdate, id, mediaType, encoding string, body io.Reader) (int, map[string]any) {
	t.Helper()
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("test", "1"))
	group := huma.NewGroup(api)
	group.UseMiddleware(httpjson.ParseBody)
	RegisterUpdate(group, w)
	req := httptest.NewRequest("PUT", "/api/users/"+id, body)
	if mediaType != "" {
		req.Header.Set("Content-Type", mediaType)
	}
	if encoding != "" {
		req.Header.Set("Content-Encoding", encoding)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var result map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("status %d unreadable result: %v", rec.Code, err)
	}
	return rec.Code, result
}

func TestUpdateHTTPFieldSemantics(t *testing.T) {
	const body = `{"status":"disabled","trafficLimitGb":3,"trafficLimitStrategy":"rolling","expireAt":"2024-02-29T01:02:03.9876543212345Z","hwidDeviceLimit":0,"description":null,"tag":"","telegramId":"0009223372036854775807","email":"a+b@example.test","groupIds":["eeeeeeee-eeee-0eee-eeee-eeeeeeeeeeee"],"routingPreset":null,"customRoutingPresetId":"AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA","enabledProtocols":["mieru","xray","mieru"],"username":"ignored"}`
	w := new(captureUpdate)
	status, out := updateRequest(t, w, updateID, "Application/JSON; charset=utf-8", "", strings.NewReader(body))
	at := time.Date(2024, 2, 29, 1, 2, 3, 987000000, time.UTC)
	want := UpdateUserInput{
		Status: new("disabled"), TrafficLimitGb: Field[int64]{true, new(int64(3))}, TrafficLimitStrategy: new("rolling"),
		ExpireAt: Field[time.Time]{true, &at}, HwidDeviceLimit: Field[int32]{true, new(int32(0))},
		Description: Field[string]{Set: true}, Tag: Field[string]{true, new("")},
		TelegramID: Field[int64]{true, new(int64(9223372036854775807))}, Email: Field[string]{true, new("a+b@example.test")},
		GroupIDs: &[]uuid.UUID{uuid.MustParse("eeeeeeee-eeee-0eee-eeee-eeeeeeeeeeee")}, RoutingPreset: Field[string]{Set: true},
		CustomRoutingPresetID: Field[uuid.UUID]{true, new(uuid.MustParse(updateID))}, EnabledProtocols: &[]string{"mieru", "xray", "mieru"},
	}
	if status != 200 || w.calls != 1 || w.id != uuid.MustParse(updateID) || !reflect.DeepEqual(w.edit, want) || out["username"] != "saved" {
		t.Fatalf("status=%d got=%#v body=%v", status, w.edit, out)
	}
	for _, raw := range []string{"", "\t\n", `{}`, `{"unknown":"IGNORED"}`} {
		status, _ = updateRequest(t, w, updateID, "application/json", "", strings.NewReader(raw))
		if status != 200 || !reflect.DeepEqual(w.edit, UpdateUserInput{}) {
			t.Fatalf("empty edit %q: %d %#v", raw, status, w.edit)
		}
	}
	status, _ = updateRequest(t, w, updateID, "application/json", "", strings.NewReader(`{"groupIds":[],"enabledProtocols":[],"status":"disabled","status":"active","telegramId":-17}`))
	if status != 200 || w.edit.GroupIDs == nil || len(*w.edit.GroupIDs) != 0 || w.edit.EnabledProtocols == nil || *w.edit.Status != "active" || *w.edit.TelegramID.Value != -17 {
		t.Fatalf("explicit empty edit or duplicate property: %#v", w.edit)
	}
}

func TestUpdateHTTPZodIssueOrderAndUnion(t *testing.T) {
	w := new(captureUpdate)
	raw := `{"enabledProtocols":[false],"customRoutingPresetId":"not-valid","routingPreset":"proxy-all","groupIds":[1,"bad"],"email":"@","telegramId":0.5,"tag":"` + strings.Repeat("🧊", 65) + `","hwidDeviceLimit":-1,"expireAt":"2024-02-29T12:00:00+00:00","trafficLimitStrategy":null,"trafficLimitGb":"1","status":"limited"}`
	status, out := updateRequest(t, w, updateID, "application/json", "", strings.NewReader(raw))
	if status != 400 || out["error"] != "VALIDATION_ERROR" || w.calls != 0 {
		t.Fatalf("status %d result %v calls %d", status, out, w.calls)
	}
	type issue struct {
		Code   string
		Path   []any
		Errors [][]map[string]any
	}
	var got []issue
	data, _ := json.Marshal(out["issues"])
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	want := []struct {
		c string
		p []any
	}{
		{"invalid_value", []any{"status"}}, {"invalid_type", []any{"trafficLimitGb"}}, {"invalid_value", []any{"trafficLimitStrategy"}},
		{"invalid_format", []any{"expireAt"}}, {"too_small", []any{"hwidDeviceLimit"}}, {"too_big", []any{"tag"}}, {"invalid_union", []any{"telegramId"}},
		{"invalid_format", []any{"email"}}, {"invalid_type", []any{"groupIds", 0.0}}, {"invalid_format", []any{"groupIds", 1.0}},
		{"invalid_format", []any{"customRoutingPresetId"}}, {"invalid_value", []any{"enabledProtocols", 0.0}},
	}
	if len(got) != len(want) {
		t.Fatalf("issues: %s", data)
	}
	for i, issue := range want {
		if got[i].Code != issue.c || !reflect.DeepEqual(got[i].Path, issue.p) {
			t.Fatalf("issue %d: %#v", i, got[i])
		}
	}
	union := got[6].Errors
	if len(union) != 2 || union[0][0]["expected"] != "int" || union[1][0]["expected"] != "string" || !reflect.DeepEqual(union[0][0]["path"], []any{}) {
		t.Fatalf("union: %#v", union)
	}
	status, out = updateRequest(t, w, updateID, "application/json", "", strings.NewReader(`{"routingPreset":"proxy-all","customRoutingPresetId":"nope"}`))
	if status != 400 || len(out["issues"].([]any)) != 2 || out["issues"].([]any)[1].(map[string]any)["message"] != bothUpdatePresets {
		t.Fatalf("continuable issue + refine: %v", out)
	}
}

func TestUpdateHTTPParserAndWriterErrors(t *testing.T) {
	t.Run("parser before UUID and schema", func(t *testing.T) {
		for _, tc := range []struct {
			id, media, raw string
			status         int
			code, message  string
		}{
			{"bad", "application/json", "{", 400, "REQUEST_REJECTED", "Expected property name or '}' in JSON at position 1 (line 1 column 2)"},
			{"bad", "application/json", "123 4", 400, "REQUEST_REJECTED", "Unexpected non-whitespace character after JSON at position 4 (line 1 column 5)"},
			{"bad", "application/json", "[", 400, "REQUEST_REJECTED", "Unexpected end of JSON input"},
			{"bad", "application/json", "01", 400, "REQUEST_REJECTED", "Unexpected number in JSON at position 1 (line 1 column 2)"},
			{"bad", "application/json", "1.", 400, "REQUEST_REJECTED", "Unterminated fractional number in JSON at position 2 (line 1 column 3)"},
			{"bad", "application/json", "\"a", 400, "REQUEST_REJECTED", "Unterminated string in JSON at position 2 (line 1 column 3)"},
			{"bad", "application/json", "\"\\q\"", 400, "REQUEST_REJECTED", "Bad escaped character in JSON at position 2 (line 1 column 3)"},
			{"bad", "application/json", "undefined", 400, "REQUEST_REJECTED", "\"undefined\" is not valid JSON"},
			{"bad", "application/json", strings.Repeat("x", 40), 400, "REQUEST_REJECTED", "Unexpected token 'x', \"xxxxxxxxxx\"... is not valid JSON"},
			{"bad", "application/json", "\r\n{\"🧊\":2,}", 400, "REQUEST_REJECTED", "Expected double-quoted property name in JSON at position 10 (line 2 column 9)"},
			{"bad", "application/xml", "", 415, "REQUEST_REJECTED", "Unsupported Media Type"},
			{updateID, "", "payload", 415, "REQUEST_REJECTED", "Unsupported Media Type"},
			{"bad", "application/json", "null", 400, "VALIDATION_ERROR", "Invalid input"},
			{updateID, "", "", 400, "VALIDATION_ERROR", "Invalid input"}, {updateID, "text/plain", "{}", 400, "VALIDATION_ERROR", "Invalid input"},
			{updateID, "application/json", strings.Repeat("x", httpjson.BodyLimit+1), 413, "REQUEST_REJECTED", "Request body is too large"},
		} {
			w := new(captureUpdate)
			status, out := updateRequest(t, w, tc.id, tc.media, "", strings.NewReader(tc.raw))
			if status != tc.status || out["error"] != tc.code || out["message"] != tc.message || w.calls != 0 {
				t.Errorf("id=%s len=%d: %d %v", tc.id, len(tc.raw), status, out)
			}
			if tc.id == "bad" && tc.raw == "null" {
				path := out["issues"].([]any)[0].(map[string]any)["path"]
				if !reflect.DeepEqual(path, []any{"id"}) {
					t.Errorf("UUID lost precedence: %v", out)
				}
			}
		}
	})
	t.Run("domain refusals", func(t *testing.T) {
		raw := `{"customRoutingPresetId":"` + updateID + `"}`
		for _, tc := range []struct {
			err           error
			status        int
			code, message string
		}{
			{ErrMembershipUserNotFound, 404, "NOT_FOUND", "User " + updateID + " not found"},
			{ErrUserRoutingPresetNotFound, 400, "ROUTING_PRESET_NOT_FOUND", "Routing preset " + updateID + " does not exist"},
			{ErrMembershipSquadNotFound, 409, "REFERENCED", "This record is still used by another one, remove that use first"},
			{errors.New("mock database failure containing private information"), 500, "INTERNAL_ERROR", "Internal server error"},
		} {
			w := &captureUpdate{err: tc.err}
			status, out := updateRequest(t, w, updateID, "application/json", "", strings.NewReader(raw))
			if status != tc.status || out["error"] != tc.code || out["message"] != tc.message || w.calls != 1 {
				t.Fatalf("%v: %d %v", tc.err, status, out)
			}
			if tc.err == ErrUserRoutingPresetNotFound && out["field"] != "customRoutingPresetId" {
				t.Fatalf("missing field: %v", out)
			}
		}
	})
}

func TestUpdateHTTPNumberBounds(t *testing.T) {
	for _, tc := range []struct {
		body, overflow string
		status         int
	}{
		{`{"hwidDeviceLimit":2147483648}`, "hwidDeviceLimit", 200}, {`{"telegramId":"9223372036854775808"}`, "telegramId", 200},
		{`{"telegramId":1e309}`, "", 400}, {`{"telegramId":"-1"}`, "", 400}, {`{"trafficLimitGb":9007199254740992}`, "", 400},
		{`{"trafficLimitGb":0}`, "", 400}, {`{"hwidDeviceLimit":0.1}`, "", 400}, {`{"telegramId":-9007199254740991}`, "", 200},
	} {
		w := new(captureUpdate)
		status, out := updateRequest(t, w, updateID, "application/json", "", strings.NewReader(tc.body))
		if status != tc.status || w.edit.OutOfRangeField != tc.overflow {
			t.Fatalf("%s: got %d with overflow %q, %v", tc.body, status, w.edit.OutOfRangeField, out)
		}
	}
}

// Encoded with Node's native brotliCompressSync / zstdCompressSync. The mixed
// edit exercises nullable fields, zero, expiry and clearing all memberships.
func TestUpdateHTTPNodeCodecsAndScopeOrder(t *testing.T) {
	for encoding, hexPayload := range map[string]string{
		"br":   "1b6700c08c942eee14f4afdeb4dffcdbbc96046f33da4dc4d604339ba8b03b9d1c389cfeeba105596081596e63dbe1748ac76e41f9d0600c97e07ab775447878c45ac10502ce1493f54aa526f5ab266bb4865c6ab711bc4e5c0b13574b7bd0fbf103",
		"zstd": "28b52ffd20681d030082c6171d604fdae823c86eefbf2ebb8ac1c70e385c890302bf5cc01e2441107401194743cf54026a94e8f9add526fa27f5ef8c403a00026a01d5800b0136e93483c4bcbe0f1b3174d91fea9b25ac58085716a1d812f95ded7a24c6ea7ad63a353b2600",
	} {
		body, err := hex.DecodeString(hexPayload)
		if err != nil {
			t.Fatal(err)
		}
		w := new(captureUpdate)
		mux := http.NewServeMux()
		api := humago.New(mux, huma.DefaultConfig("test", "1"))
		group := huma.NewGroup(api)
		// The application supplies verification before parsing and scopes after.
		group.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
			if ctx.Header("Test-Login") != "valid" {
				ctx.SetStatus(401)
				return
			}
			next(ctx)
		})
		group.UseMiddleware(httpjson.ParseBody)
		group.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
			if ctx.Header("Test-Scope") != "write" {
				ctx.SetStatus(403)
				return
			}
			next(ctx)
		})
		RegisterUpdate(group, w)
		for _, tc := range []struct {
			login, scope string
			data         []byte
			want         int
		}{
			{"expired", "write", body[:2], 401}, {"valid", "read", body[:2], 400},
			{"valid", "read", body, 403}, {"valid", "write", body, 200},
		} {
			req := httptest.NewRequest("PUT", "/api/users/"+updateID, stdbytes.NewReader(tc.data))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Content-Encoding", encoding)
			req.Header.Set("Test-Login", tc.login)
			req.Header.Set("Test-Scope", tc.scope)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != tc.want || tc.want != 200 && w.calls != 0 {
				t.Fatalf("%s %s %s: %d, calls %d: %s", encoding, tc.login, tc.scope, rec.Code, w.calls, rec.Body.String())
			}
		}
		wantExpiry := time.Date(2026, 12, 4, 9, 8, 7, 123000000, time.UTC)
		if w.calls != 1 || w.edit.ExpireAt.Value == nil || !w.edit.ExpireAt.Value.Equal(wantExpiry) || w.edit.HwidDeviceLimit.Value == nil || *w.edit.HwidDeviceLimit.Value != 0 || w.edit.GroupIDs == nil || len(*w.edit.GroupIDs) != 0 || !w.edit.Tag.Set || w.edit.Tag.Value != nil || w.edit.Status == nil || *w.edit.Status != "disabled" {
			t.Fatalf("%s changed decoded edit: %#v", encoding, w.edit)
		}
		both := append(stdbytes.Clone(body), body...)
		// The Huma middleware receives the same request bytes in one read or
		// multiple reads. No write may depend on that transport boundary.
		for _, tc := range []struct {
			name  string
			wire  []byte
			split int
			want  int
		}{
			{"single frame", body, len(body), 200},
			{"split in header", body, 1, 200},
			{"split at last byte", body, len(body) - 1, 200},
			{"two frames in one buffer", both, len(both), 400},
			{"two frames split at boundary", both, len(body), 400},
			{"two frames split inside first", both, 7, 400},
			{"one trailing byte", append(stdbytes.Clone(body), 0), len(body), 400},
		} {
			t.Run(encoding+"/"+tc.name, func(t *testing.T) {
				var r io.Reader = stdbytes.NewReader(tc.wire)
				if tc.split != len(tc.wire) {
					r = io.MultiReader(stdbytes.NewReader(tc.wire[:tc.split]), stdbytes.NewReader(tc.wire[tc.split:]))
				}
				w := new(captureUpdate)
				got, out := updateRequest(t, w, updateID, "application/json", encoding, r)
				if got != tc.want {
					t.Fatalf("want %d, got %d %v", tc.want, got, out)
				}
				if tc.want == 400 {
					if w.calls != 0 || out["error"] != "REQUEST_REJECTED" || out["message"] != "Could not decompress the request payload using the provided encoding" {
						t.Fatalf("refused body reached writer or changed answer: %d %v", w.calls, out)
					}
				} else if w.calls != 1 || w.edit.Status == nil || *w.edit.Status != "disabled" {
					t.Fatalf("incomplete edit: %d %#v", w.calls, w.edit)
				}
			})
		}
	}
}

func TestUpdateHTTPContentEncoding(t *testing.T) {
	for _, encoding := range []string{"gzip", "deflate", "br", "zstd"} {
		for _, size := range []int{2, httpjson.BodyLimit, httpjson.BodyLimit + 1} {
			var compressed stdbytes.Buffer
			var enc io.WriteCloser
			switch encoding {
			case "gzip":
				enc = gzip.NewWriter(&compressed)
			case "deflate":
				enc = zlib.NewWriter(&compressed)
			case "br":
				enc = brotli.NewWriterLevel(&compressed, 1)
			case "zstd":
				var err error
				enc, err = zstd.NewWriter(&compressed, zstd.WithEncoderConcurrency(1))
				if err != nil {
					t.Fatal(err)
				}
			}
			data := "{}"
			if size > 2 {
				data = strings.Repeat(" ", size)
			}
			if _, err := io.WriteString(enc, data); err != nil {
				t.Fatal(err)
			}
			if err := enc.Close(); err != nil {
				t.Fatal(err)
			}
			w := new(captureUpdate)
			status, out := updateRequest(t, w, updateID, "application/json", encoding, &compressed)
			if size <= httpjson.BodyLimit && (status != 200 || w.calls != 1) || size > httpjson.BodyLimit && (status != 413 || w.calls != 0) {
				t.Fatalf("%s %d: %d %v", encoding, size, status, out)
			}
		}
	}
	for _, encoding := range []string{"gzip", "deflate", "br", "zstd"} {
		w := new(captureUpdate)
		status, out := updateRequest(t, w, updateID, "application/json", encoding, strings.NewReader(strings.Repeat("x", httpjson.BodyLimit+1)))
		if status != 413 || w.calls != 0 {
			t.Fatalf("%s oversized encoded input: %d %v", encoding, status, out)
		}
	}
	for _, encoding := range []string{"gzip", "deflate", "br", "zstd", "unsupported"} {
		w := new(captureUpdate)
		status, out := updateRequest(t, w, updateID, "application/json", encoding, strings.NewReader("broken"))
		if encoding == "unsupported" && status != 415 || encoding != "unsupported" && status != 400 || out["error"] != "REQUEST_REJECTED" || w.calls != 0 {
			t.Fatalf("%s: %d %v", encoding, status, out)
		}
	}
}
