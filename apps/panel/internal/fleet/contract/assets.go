package contract

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/google/uuid"
)

const maxAssetBytes = 64 << 20

var (
	assetNamePattern       = regexp.MustCompile(`^(geosite\.dat|geoip\.dat|iceslab-[a-z0-9-]{1,32}\.dat|iceslab-[a-z0-9-]{1,32}\.[a-z0-9@!_-]{1,64}\.json)$`)
	errInvalidAssetCommand = errors.New("invalid node asset command")
)

// AssetFile is the bounded public projection returned by the node's geo
// asset endpoints. It deliberately contains no file contents or paths.
type AssetFile struct {
	Name   string `json:"name"`
	Sha256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type assetListResponse struct {
	Files []AssetFile `json:"files"`
}

// ListAssets reads GET /assets over the pinned/registered mTLS transport.
func (t *UserTransport) ListAssets(ctx context.Context, nodeID uuid.UUID) ([]AssetFile, error) {
	resp, err := t.requestAsset(ctx, nodeID, http.MethodGet, "/assets", nil, "")
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrAgentUnsupported
	}
	if resp.StatusCode != http.StatusOK {
		return nil, ErrAgentUnconfirmed
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAssetBytes+1))
	if err != nil || len(body) > maxAssetBytes {
		return nil, ErrAgentUnconfirmed
	}
	var out assetListResponse
	if !decodeAssetJSON(body, &out) || out.Files == nil {
		return nil, ErrAgentUnconfirmed
	}
	seen := make(map[string]struct{}, len(out.Files))
	for i := range out.Files {
		if !validAssetFile(out.Files[i]) {
			return nil, ErrAgentUnconfirmed
		}
		if _, ok := seen[out.Files[i].Name]; ok {
			return nil, ErrAgentUnconfirmed
		}
		seen[out.Files[i].Name] = struct{}{}
	}
	return out.Files, nil
}

// PutAsset writes one complete asset using PUT /assets/{name}. The hash is
// checked before any network request and again against the agent's response.
func (t *UserTransport) PutAsset(ctx context.Context, nodeID uuid.UUID, name string, body []byte, sha256Hex string) (AssetFile, error) {
	if !ValidAssetName(name) || len(body) > maxAssetBytes || !validAssetSHA(sha256Hex) {
		return AssetFile{}, errInvalidAssetCommand
	}
	hash := sha256.Sum256(body)
	got := hex.EncodeToString(hash[:])
	if strings.ToLower(sha256Hex) != got {
		return AssetFile{}, errInvalidAssetCommand
	}
	path := "/assets/" + name
	resp, err := t.requestAsset(ctx, nodeID, http.MethodPut, path, body, got)
	if err != nil {
		return AssetFile{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return AssetFile{}, ErrAgentUnsupported
	}
	if resp.StatusCode != http.StatusOK {
		return AssetFile{}, ErrAgentUnconfirmed
	}
	reply, err := io.ReadAll(io.LimitReader(resp.Body, 16<<10+1))
	if err != nil || len(reply) > 16<<10 {
		return AssetFile{}, ErrAgentUnconfirmed
	}
	var out AssetFile
	if !decodeAssetJSON(reply, &out) || out.Name != name || out.Sha256 != got || out.Size != int64(len(body)) {
		return AssetFile{}, ErrAgentUnconfirmed
	}
	return out, nil
}

func validAssetSHA(s string) bool {
	return len(s) == sha256.Size*2 && strings.Trim(strings.ToLower(s), "0123456789abcdef") == ""
}

func validAssetFile(f AssetFile) bool {
	return ValidAssetName(f.Name) && validAssetSHA(f.Sha256) && f.Size >= 0 && f.Size <= maxAssetBytes
}

func decodeAssetJSON(body []byte, dst any) bool {
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(dst); err != nil {
		return false
	}
	var extra any
	return dec.Decode(&extra) == io.EOF
}

// requestAsset is the raw-body sibling of requestAgent. Keeping it separate
// prevents []byte from being JSON/base64 encoded while preserving the same
// registered-address and client-certificate selection rules.
func (t *UserTransport) requestAsset(ctx context.Context, nodeID uuid.UUID, method, path string, body []byte, sha256Hex string) (*http.Response, error) {
	if nodeID == uuid.Nil {
		return nil, errInvalidAssetCommand
	}
	target := t.pinned
	if target == nil {
		var err error
		target, err = t.nodes.transportTarget(ctx, nodeID, nil)
		if err != nil {
			return nil, err
		}
	}
	if target.node != nodeID {
		return nil, ErrAgentUnavailable
	}
	client, err := t.httpClient(target.material)
	if err != nil {
		return nil, err
	}
	endpoint := url.URL{Scheme: "https", Host: target.host, Path: path}
	isPut := method == http.MethodPut
	var reader io.Reader
	if isPut {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint.String(), reader)
	if err != nil {
		return nil, ErrAgentUnavailable
	}
	if isPut {
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("X-Content-Sha256", sha256Hex)
	}
	if path == "/assets" {
		if tr, ok := client.Transport.(*http.Transport); ok {
			one := tr.Clone()
			one.DisableKeepAlives = true
			client = &http.Client{Transport: one, CheckRedirect: client.CheckRedirect, Timeout: client.Timeout}
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("read node assets: %w", ctx.Err())
		}
		return nil, ErrAgentUnconfirmed
	}
	return resp, nil
}

// ValidAssetName reports whether the node accepts this Geo file name.
func ValidAssetName(name string) bool { return assetNamePattern.MatchString(name) }
