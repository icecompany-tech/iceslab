package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/curve25519"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/views/nodes"
)

type warpRegisterWriter struct {
	pool  *pgxpool.Pool
	queue interface {
		EnqueueInboundSync(context.Context, pgx.Tx, uuid.UUID) error
	}
	client *http.Client
}

func registerNodeWarp(api huma.API, w warpRegisterWriter, fleetNodes *contract.Nodes) {
	type input struct {
		ID string `path:"id"`
	}
	huma.Register(api, huma.Operation{OperationID: "registerNodeWarp", Method: http.MethodPost, Path: "/api/nodes/{id}/warp/register", Tags: []string{"nodes"}}, func(ctx context.Context, in *input) (*struct{ Body nodes.PublicNode }, error) {
		id, err := uuid.Parse(in.ID)
		if err != nil {
			return nil, httpjson.Refused(400, kernel.Refuse("VALIDATION_ERROR", "invalid node id"))
		}
		var priv [32]byte
		if _, err = rand.Read(priv[:]); err != nil {
			return nil, fmt.Errorf("generate WARP key: %w", err)
		}
		pub, err := curve25519.X25519(priv[:], curve25519.Basepoint)
		if err != nil {
			return nil, fmt.Errorf("derive WARP public key: %w", err)
		}
		creds, err := registerWarpDevice(ctx, w.client, base64.StdEncoding.EncodeToString(pub), base64.StdEncoding.EncodeToString(priv[:]))
		if err != nil {
			return nil, err
		}
		data, _ := json.Marshal(creds)
		err = pgx.BeginTxFunc(ctx, w.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			var found bool
			if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM nodes WHERE id=$1 AND deleted_at IS NULL)`, id).Scan(&found); e != nil {
				return fmt.Errorf("check WARP node: %w", e)
			}
			if !found {
				return pgx.ErrNoRows
			}
			if _, e := tx.Exec(ctx, `UPDATE nodes SET warp_enabled=true, warp_account=$2::jsonb, updated_at=now() WHERE id=$1`, id, data); e != nil {
				return fmt.Errorf("save WARP registration: %w", e)
			}
			if w.queue != nil {
				return w.queue.EnqueueInboundSync(ctx, tx, id)
			}
			return nil
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, httpjson.MissingID("Node", in.ID)
		}
		if err != nil {
			return nil, fmt.Errorf("register WARP transaction: %w", err)
		}
		row, ok, err := fleetNodes.Live(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("read node after WARP registration: %w", err)
		}
		if !ok {
			return nil, httpjson.MissingID("Node", in.ID)
		}
		return &struct{ Body nodes.PublicNode }{Body: nodes.CreatedNode(row)}, nil
	})
}

type warpCredentials struct {
	SecretKey string   `json:"secretKey"`
	PublicKey string   `json:"publicKey"`
	Address   []string `json:"address"`
	Endpoint  string   `json:"endpoint"`
	Reserved  []int    `json:"reserved"`
	ClientID  string   `json:"clientId"`
	DeviceID  string   `json:"deviceId"`
	Token     string   `json:"token"`
	License   string   `json:"license"`
}

func registerWarpDevice(ctx context.Context, client *http.Client, publicKey, privateKey string) (warpCredentials, error) {
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	body, _ := json.Marshal(map[string]any{"install_id": "", "tos": time.Now().UTC().Format(time.RFC3339), "key": publicKey, "fcm_token": "", "type": "Android", "model": "PC", "locale": "en_US"})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.cloudflareclient.com/v0a884/reg", bytes.NewReader(body))
	if err != nil {
		return warpCredentials{}, fmt.Errorf("prepare WARP request: %w", err)
	}
	req.Header.Set("User-Agent", "okhttp/3.12.1")
	req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	res, err := client.Do(req)
	if err != nil {
		return warpCredentials{}, fmt.Errorf("send WARP request: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode/100 != 2 {
		return warpCredentials{}, fmt.Errorf("WARP registration failed: HTTP %d", res.StatusCode)
	}
	payload, err := io.ReadAll(res.Body)
	if err != nil {
		return warpCredentials{}, fmt.Errorf("read WARP response: %w", err)
	}
	return parseWarpRegistration(payload, privateKey)
}

func parseWarpRegistration(payload []byte, privateKey string) (warpCredentials, error) {
	var root struct {
		ID, Token string
		Config    struct {
			ClientID  string `json:"client_id"`
			Interface struct {
				Addresses struct{ V4, V6 string } `json:"addresses"`
			} `json:"interface"`
			Peers []struct {
				PublicKey string                `json:"public_key"`
				Endpoint  struct{ Host string } `json:"endpoint"`
			} `json:"peers"`
		} `json:"config"`
		Account struct {
			License string `json:"license"`
		} `json:"account"`
	}
	if err := json.Unmarshal(payload, &root); err != nil {
		return warpCredentials{}, fmt.Errorf("decode WARP registration: %w", err)
	}
	if root.Config.Interface.Addresses.V4 == "" || len(root.Config.Peers) == 0 || root.Config.Peers[0].PublicKey == "" || root.Config.Peers[0].Endpoint.Host == "" {
		return warpCredentials{}, errors.New("WARP registration: incomplete config")
	}
	addr := []string{root.Config.Interface.Addresses.V4 + "/32"}
	if root.Config.Interface.Addresses.V6 != "" {
		addr = append(addr, root.Config.Interface.Addresses.V6+"/128")
	}
	raw, _ := base64.StdEncoding.DecodeString(root.Config.ClientID)
	reserved := []int{}
	if len(raw) >= 3 {
		reserved = []int{int(raw[0]), int(raw[1]), int(raw[2])}
	}
	return warpCredentials{SecretKey: privateKey, PublicKey: root.Config.Peers[0].PublicKey, Address: addr, Endpoint: root.Config.Peers[0].Endpoint.Host, Reserved: reserved, ClientID: root.Config.ClientID, DeviceID: root.ID, Token: root.Token, License: root.Account.License}, nil
}
