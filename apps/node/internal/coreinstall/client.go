package coreinstall

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

// The agent can relay only an opaque ticket or a status lookup to this fixed
// local socket. Every authorization decision is repeated by its owner.
var client = &http.Client{
	Timeout: 3 * time.Second,
	Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", Socket)
	}},
}

func Capability(ctx context.Context, nodeID string) *dto.CoreInstallations {
	if !UUID.MatchString(nodeID) {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, "GET", "http://local/enrolled/"+nodeID, nil)
	if err != nil {
		return nil
	}
	res, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 1025))
	var cap dto.CoreInstallations
	if err != nil || len(data) > 1024 || strict(data, &cap) != nil || cap.Version != 1 {
		return nil
	}
	return &cap
}

func failure(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
}

func OperationID(path string) string {
	id, ok := strings.CutPrefix(path, "/core-installations/")
	if ok && UUID.MatchString(id) {
		return id
	}
	return ""
}

func Relay(w http.ResponseWriter, r *http.Request, nodeID string) {
	if OperationID(r.URL.Path) == "" || r.URL.RawQuery != "" || !UUID.MatchString(nodeID) {
		failure(w, 400, "INVALID_TICKET")
		return
	}
	if r.Method != "PUT" && r.Method != "GET" {
		failure(w, 405, "METHOD_NOT_ALLOWED")
		return
	}
	if r.Method == "GET" && (r.ContentLength > 0 || len(r.TransferEncoding) > 0) {
		failure(w, 400, "INVALID_TICKET")
		return
	}
	var in io.Reader
	if r.Method == "PUT" {
		in = http.MaxBytesReader(w, r.Body, Limit)
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, "http://local"+r.URL.Path, in)
	if err != nil {
		failure(w, 400, "INVALID_TICKET")
		return
	}
	req.Header.Set("X-Iceslab-Node", nodeID)
	res, err := client.Do(req)
	if err != nil {
		failure(w, 503, "INSTALLER_UNAVAILABLE")
		return
	}
	defer res.Body.Close()
	// The socket has no log/output endpoint and only replies with bounded JSON.
	b, err := io.ReadAll(io.LimitReader(res.Body, 4097))
	if err != nil || len(b) > 4096 || !json.Valid(b) {
		failure(w, 503, "INSTALLER_UNAVAILABLE")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(res.StatusCode)
	_, _ = w.Write(b)
}
