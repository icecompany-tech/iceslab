package app

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"net/netip"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/awgprofile"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
	"github.com/jackc/pgx/v5/pgxpool"
)

// AWGOwnerEndpoint belongs on a dedicated mTLS listener for the owner service,
// never the public subscription or operator router. The service attests the
// account and explicit user approval. It cannot select a different binding.
type AWGOwnerEndpoint struct {
	portPool     *pgxpool.Pool
	ClientSHA256 [sha256.Size]byte
	Target       awgdevices.Target
	ProfileID    uuid.UUID
	Host         netip.Addr
	Generation3  bool // require a 3.1 profile even if the binding later changes
}

func (e AWGOwnerEndpoint) trusted(t *tls.ConnectionState) bool {
	if e.ClientSHA256 == [sha256.Size]byte{} || t == nil || len(t.PeerCertificates) == 0 || len(t.VerifiedChains) == 0 || len(t.VerifiedChains[0]) == 0 {
		return false
	}
	cert := t.PeerCertificates[0]
	now := time.Now()
	return cert.Equal(t.VerifiedChains[0][0]) && !now.Before(cert.NotBefore) && now.Before(cert.NotAfter) && sha256.Sum256(cert.Raw) == e.ClientSHA256
}

func parseOwnerIssue(raw []byte, profile uuid.UUID) (awgdevices.OwnerIssue, bool) {
	fields, ok := strictOperatorFields(raw, 8)
	if !ok {
		return awgdevices.OwnerIssue{}, false
	}
	return parseOwnerIssueFields(fields, profile)
}

func parseOwnerIssueFields(fields map[string]json.RawMessage, profile uuid.UUID) (awgdevices.OwnerIssue, bool) {
	var o awgdevices.OwnerIssue
	o.ProfileID = profile
	if val, present := fields["pskSha256"]; present {
		if json.Unmarshal(val, &o.PSKSHA256) != nil || !wire.ValidAWGPSKDigest(o.PSKSHA256) {
			return awgdevices.OwnerIssue{}, false
		}
		delete(fields, "pskSha256")
	}
	if len(fields) != 7 {
		return awgdevices.OwnerIssue{}, false
	}
	var ok bool
	o.OwnerID, o.TelegramID, ok = parseAWGOwnerPair(fields)
	if !ok {
		return awgdevices.OwnerIssue{}, false
	}
	o.OperationID, ok = parseAWGOwnerUUID(fields["operationId"])
	if !ok {
		return awgdevices.OwnerIssue{}, false
	}
	o.DeviceID, ok = parseAWGOwnerUUID(fields["deviceId"])
	if !ok {
		return awgdevices.OwnerIssue{}, false
	}
	valid := json.Unmarshal(fields["issuedAt"], &o.IssuedAt) == nil && o.IssuedAt > 0 &&
		json.Unmarshal(fields["ownerVersion"], &o.OwnerVersion) == nil && o.OwnerVersion > 0 &&
		json.Unmarshal(fields["publicKey"], &o.PublicKey) == nil && len(o.PublicKey) == 44
	return o, valid
}

func parseOwnerRevocation(raw []byte, profile uuid.UUID) (awgdevices.OwnerIssue, int64, bool) {
	fields, ok := strictOperatorFields(raw, 9)
	var revision int64
	if !ok || json.Unmarshal(fields["expectedRevision"], &revision) != nil || revision < 1 {
		return awgdevices.OwnerIssue{}, 0, false
	}
	delete(fields, "expectedRevision")
	issue, ok := parseOwnerIssueFields(fields, profile)
	return issue, revision, ok
}

func parseAWGOwnerUUID(raw json.RawMessage) (uuid.UUID, bool) {
	var text string
	if json.Unmarshal(raw, &text) != nil {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(text)
	return id, err == nil && id != uuid.Nil && id.String() == text
}

func parseAWGOwnerPair(fields map[string]json.RawMessage) (uuid.UUID, int64, bool) {
	id, ok := parseAWGOwnerUUID(fields["ownerId"])
	var telegramID int64
	ok = ok && json.Unmarshal(fields["telegramId"], &telegramID) == nil && telegramID > 0
	return id, telegramID, ok
}

func serveAWGOwnerVersion(w http.ResponseWriter, r *http.Request, raw []byte, lookup func(context.Context, uuid.UUID, int64) (int64, error)) {
	fields, ok := strictOperatorFields(raw, 2)
	if !ok || len(fields) != 2 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	owner, telegramID, ok := parseAWGOwnerPair(fields)
	if !ok {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	version, err := lookup(r.Context(), owner, telegramID)
	if err != nil || version <= 0 {
		w.WriteHeader(http.StatusConflict)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]int64{"ownerVersion": version})
}

// Handler exposes account version lookup, reservation, issuance and withdrawal
// on the pinned mTLS listener. It accepts no browser or bearer credentials.
func (e AWGOwnerEndpoint) Handler(store *awgdevices.Store, agent awgdevices.Agent) http.Handler {
	var lookup func(context.Context, uuid.UUID, int64) (int64, error)
	if store != nil {
		lookup = store.OwnerVersion
	}
	return e.ownerHandler(store, agent, lookup)
}

func (e AWGOwnerEndpoint) ownerHandler(store *awgdevices.Store, agent awgdevices.Agent, lookup func(context.Context, uuid.UUID, int64) (int64, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if !e.trusted(r.TLS) {
			w.WriteHeader(http.StatusForbidden)
			return
		}

		path := r.URL.EscapedPath()
		ports := path == "/v1/awg/router-ports" && e.portPool != nil
		versionLookup := path == "/v1/awg/owner-version"
		revoke := path == "/v1/awg/revoke"
		reserve := path == "/v1/awg/reserve"
		if r.Method != http.MethodPost || (!ports && !versionLookup && !reserve && !revoke && path != "/v1/awg/issue") ||
			r.URL.RawQuery != "" || r.URL.ForceQuery || len(r.Header.Values("Origin")) != 0 ||
			len(r.Header.Values("Authorization")) != 0 || len(r.Header.Values("Cookie")) != 0 ||
			len(r.Header.Values("Content-Type")) != 1 || r.Header.Get("Content-Type") != "application/json" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		// A broken ingress can stop new grants. It must not prevent lookup
		// of the account version needed for a withdrawal.
		if (versionLookup && lookup == nil) ||
			(!versionLookup && (store == nil || agent == nil || (!revoke && !awgprofile.ValidEndpointIPv4(e.Host)))) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2048))
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if ports {
			e.serveRouterPorts(w, r, raw)
			return
		}
		raw, expected, status := e.scopeRequest(raw, path == "/v1/awg/issue")
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		if versionLookup {
			serveAWGOwnerVersion(w, r, raw, lookup)
			return
		}
		if revoke {
			issue, revision, ok := parseOwnerRevocation(raw, e.ProfileID)
			if !ok {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if err := store.RevokeForOwner(r.Context(), issue, revision); err != nil {
				w.WriteHeader(http.StatusConflict)
				return
			}
			w.WriteHeader(http.StatusAccepted)
			return
		}
		issue, ok := parseOwnerIssue(raw, e.ProfileID)
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		issue.Generation3 = e.Generation3
		issue.ExpectedRevision = expected
		if reserve {
			revision, err := store.ReserveForOwner(r.Context(), e.Target, issue)
			if err != nil {
				w.WriteHeader(http.StatusConflict)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]int64{"revision": revision})
			return
		}
		params, err := store.IssueForOwner(r.Context(), agent, e.Target, issue)
		if err != nil {
			w.WriteHeader(http.StatusConflict)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			OperationID uuid.UUID `json:"operationId"`
			Host        string    `json:"host"`
			awgdevices.ClientParameters
		}{issue.OperationID, e.Host.String(), params})
	})
}

// Older trusted callers use a listener-specific certificate without
// carrying a target. The bot adapter explicitly binds every request,
// including the version lookup, to the endpoint selected at approval.
func (e AWGOwnerEndpoint) scopeRequest(raw []byte, forIssue bool) ([]byte, int64, int) {
	fields, ok := strictOperatorFields(raw, 11)
	if !ok {
		return nil, 0, http.StatusBadRequest
	}
	binding, hasBinding := fields["bindingId"]
	generation, hasGeneration := fields["generation"]
	if !hasBinding && !hasGeneration {
		return raw, 0, 0
	}
	id, ok := parseAWGOwnerUUID(binding)
	var g int
	if !ok || json.Unmarshal(generation, &g) != nil || (g != 1 && g != 3) {
		return nil, 0, http.StatusBadRequest
	}
	if id != e.Target.BindingID || (g == 3) != e.Generation3 {
		return nil, 0, http.StatusConflict
	}
	var revision int64
	if forIssue {
		if json.Unmarshal(fields["expectedRevision"], &revision) != nil || revision <= 0 {
			return nil, 0, http.StatusBadRequest
		}
		delete(fields, "expectedRevision")
	}
	delete(fields, "bindingId")
	delete(fields, "generation")
	clean, err := json.Marshal(fields)
	if err != nil {
		return nil, 0, http.StatusBadRequest
	}
	return clean, revision, 0
}
