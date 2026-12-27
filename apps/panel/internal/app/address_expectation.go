package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	journal "github.com/icecompany-tech/iceslab/apps/panel/internal/journal/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	viewnodes "github.com/icecompany-tech/iceslab/apps/panel/internal/views/nodes"
)

func registerAddressExpectation(api huma.API, p Parts, pool *pgxpool.Pool, origin string, clock kernel.Clock) {
	if u, err := url.Parse(origin); err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https") {
		origin = u.Scheme + "://" + u.Host
	} else {
		origin = ""
	}
	admin := authenticatedGroup(api, p.Auth, nil, coreReleaseAdmin)
	admin.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
		req, w := humago.Unwrap(ctx)
		w.Header().Set("Cache-Control", "no-store")
		if credentials := auth.CredentialsOf(req); credentials.Cookie == "" || credentials.Authorization != "" {
			httpjson.Write(w, http.StatusForbidden, map[string]string{"error": "ADMIN_SESSION_REQUIRED"})
			return
		}
		origins := req.Header.Values("Origin")
		if origin == "" || len(origins) != 1 || origins[0] != origin {
			httpjson.Write(w, http.StatusForbidden, map[string]string{"error": "SAME_ORIGIN_REQUIRED"})
			return
		}
		content, _, err := mime.ParseMediaType(req.Header.Get("Content-Type"))
		if err != nil || content != "application/json" {
			httpjson.Write(w, http.StatusUnsupportedMediaType, map[string]string{"error": "JSON_REQUIRED"})
			return
		}
		limited := http.MaxBytesReader(w, req.Body, 4096)
		defer func() { _ = limited.Close() }()
		body, err := io.ReadAll(limited)
		if err != nil || !validAddressExpectationObject(body) {
			var large *http.MaxBytesError
			if errors.As(err, &large) {
				httpjson.Write(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "ADDRESS_EXPECTATION_TOO_LARGE"})
				return
			}
			httpjson.Write(w, http.StatusBadRequest, map[string]string{"error": "INVALID_ADDRESS_EXPECTATION"})
			return
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		next(ctx)
	})
	viewnodes.RegisterAddressExpectation(admin, func(ctx context.Context, change addressinventory.ExpectationChange) (addressinventory.Inventory, error) {
		actor, err := operatorAuditActor(ctx)
		if err != nil {
			return addressinventory.Inventory{}, err
		}
		var out addressinventory.Inventory
		err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			inventory, err := addressinventory.ChangeExpectation(ctx, tx, change, clock)
			if err != nil {
				return fmt.Errorf("change address expectation: %w", err)
			}
			action := "node.addressExpectation.set"
			if change.IP == "" {
				action = "node.addressExpectation.clear"
			}
			detail, err := json.Marshal(map[string]string{
				"versionBefore": strconv.FormatInt(change.Version, 10),
				"versionAfter":  inventory.ExpectationVersion,
			})
			if err != nil {
				return fmt.Errorf("encode expectation audit versions: %w", err)
			}
			if err := journal.NewWriter(tx, nil, clock, p.Logger).Record(ctx, journal.Entry{
				Detail: detail,
				Action: action, Actor: actor, Outcome: "ok",
				Target: journal.Party{Kind: "node", ID: &change.Node, Label: "address " + change.Address.String()},
			}); err != nil {
				return fmt.Errorf("audit address expectation: %w", err)
			}
			out = inventory
			return nil
		})
		if err != nil {
			return addressinventory.Inventory{}, fmt.Errorf("commit audited address expectation: %w", err)
		}
		return out, nil
	})
}

func validAddressExpectationObject(body []byte) bool {
	d := json.NewDecoder(bytes.NewReader(body))
	begin, err := d.Token()
	if err != nil || begin != json.Delim('{') {
		return false
	}
	keys := map[string]bool{"generation": false, "revision": false, "expectationVersion": false, "expectedIp": false}
	for range len(keys) {
		key, err := d.Token()
		name, stringKey := key.(string)
		used, known := keys[name]
		if err != nil || !stringKey || !known || used {
			return false
		}
		value, err := d.Token()
		if _, stringValue := value.(string); err != nil || !stringValue {
			return false
		}
		keys[name] = true
	}
	end, err := d.Token()
	if err != nil || end != json.Delim('}') {
		return false
	}
	_, err = d.Token()
	return errors.Is(err, io.EOF)
}
