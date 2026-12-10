package coreinstall

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Only these publisher namespaces, tag conventions and per-platform names are
// eligible for independent trust. An administrator's custom source never becomes
// a publisher by naming itself in a panel ticket.
func publisherAsset(s Selection, assetURL string) (repo, tag, file string, ok bool) {
	u, err := url.Parse(assetURL)
	if err != nil || u.Host != "github.com" || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return
	}
	v, a := s.Version, s.Arch
	tag = "v" + v
	var alias string
	switch s.Engine {
	case "xray":
		repo = "XTLS/Xray-core"
		name := map[string]string{"amd64": "Xray-linux-64.zip", "arm64": "Xray-linux-arm64-v8a.zip", "armv7": "Xray-linux-arm32-v7a.zip"}[a]
		if name == "" {
			return "", "", "", false
		}
		file = name
	case "hysteria":
		repo = "HyNetworks/hysteria"
		alias = "apernet/hysteria"
		tag = "app/v" + v
		if a == "armv7" {
			a = "arm"
		}
		file = "hysteria-linux-" + a
	case "singbox":
		repo = "icecompany-tech/core-builds"
		tag = "core-singbox-v" + v
		file = "sing-box-" + v + "-iceslab-linux-" + a + ".tar.gz"
	case "mtproto":
		repo = "9seconds/mtg"
		file = "mtg-" + v + "-linux-" + a + ".tar.gz"
	case "mieru":
		repo = "enfein/mieru"
		file = "mita_" + v + "_" + a + ".deb"
	default:
		return
	}
	for _, source := range []string{repo, alias} {
		if source == "" {
			continue
		}
		prefix := "/" + source + "/releases/download/"
		if len(u.Path) >= len(prefix) && strings.EqualFold(u.Path[:len(prefix)], prefix) && u.Path[len(prefix):] == tag+"/"+file {
			return repo, tag, file, true
		}
	}
	return "", "", "", false
}

var publisherClient = &http.Client{
	Timeout: 20 * time.Second,
	// This host-only metadata lookup does not inherit proxy credentials.
	Transport: &http.Transport{DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}, TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 10 * time.Second},
	CheckRedirect: publisherRedirect,
}

// GitHub may canonicalize a renamed repository to its numeric ID. Keep the
// exact tag, TLS host and releases endpoint from the original request.
func publisherRedirect(req *http.Request, via []*http.Request) error {
	if len(via) != 1 || req.URL.Scheme != "https" || req.URL.Host != "api.github.com" || req.URL.User != nil || req.URL.RawQuery != "" || req.URL.Fragment != "" {
		return http.ErrUseLastResponse
	}
	_, tag, ok := strings.Cut(via[0].URL.Path, "/releases/tags/")
	path, okPrefix := strings.CutPrefix(req.URL.Path, "/repositories/")
	id, next, okPath := strings.Cut(path, "/releases/tags/")
	if !ok || !okPrefix || !okPath || tag != next {
		return http.ErrUseLastResponse
	}
	n, err := strconv.ParseUint(id, 10, 64)
	if err != nil || n == 0 || strconv.FormatUint(n, 10) != id {
		return http.ErrUseLastResponse
	}
	return nil
}

var errChecksum = errors.New("published checksum does not match")

func published(ctx context.Context, s Selection, assetURL string) (bool, error) {
	repo, tag, file, eligible := publisherAsset(s, assetURL)
	if !eligible {
		return false, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/repos/"+repo+"/releases/tags/"+url.PathEscape(tag), nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "iceslab-node-core-installer")
	res, err := publisherClient.Do(req)
	if err != nil {
		return false, errors.New("SOURCE_UNAVAILABLE")
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return false, nil
	}
	if res.StatusCode != http.StatusOK {
		return false, errors.New("SOURCE_UNAVAILABLE")
	}
	const limit = 4 << 20
	b, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(b) > limit {
		return false, errors.New("SOURCE_UNAVAILABLE")
	}
	var release struct {
		Tag    string `json:"tag_name"`
		Draft  bool   `json:"draft"`
		Assets []struct {
			Name   string `json:"name"`
			State  string `json:"state"`
			Digest string `json:"digest"`
			URL    string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if json.Unmarshal(b, &release) != nil {
		return false, errors.New("SOURCE_UNAVAILABLE")
	}
	if release.Draft || release.Tag != tag {
		return false, nil
	}
	for _, asset := range release.Assets {
		if asset.Name != file || asset.State != "uploaded" {
			continue
		}
		actualRepo, actualTag, actualFile, ok := publisherAsset(s, asset.URL)
		if !ok || actualRepo != repo || actualTag != tag || actualFile != file {
			return false, nil
		}
		digest, ok := strings.CutPrefix(asset.Digest, "sha256:")
		if !ok || !digestRE.MatchString(digest) {
			return false, nil
		}
		if digest != s.SHA256 {
			return false, errChecksum
		}
		return true, nil
	}
	return false, nil
}
