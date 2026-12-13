package contract

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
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

// ValidAssetName reports whether the node accepts this Geo file name.
func ValidAssetName(name string) bool { return assetNamePattern.MatchString(name) }
