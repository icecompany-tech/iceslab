package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

type greApplyDigestKey struct{}

func decodeGREApplyBody(w http.ResponseWriter, r *http.Request, req *dto.ApplyInboundsRequest) (*http.Request, error) {
	limited := http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	var wireBody bytes.Buffer
	stream := io.TeeReader(limited, &wireBody)
	dec := json.NewDecoder(stream)
	err := dec.Decode(req)
	if err == nil && req.Chain != nil && len(req.Chain.GRETunnels) != 0 {
		// The panel signs the exact marshalled request. Include the bytes already
		// buffered by the decoder, then finish reading the capped request.
		if _, err = io.Copy(io.Discard, stream); err == nil {
			if !json.Valid(wireBody.Bytes()) {
				err = errors.New("invalid GRE Apply JSON")
			} else {
				digest := sha256.Sum256(wireBody.Bytes())
				r = r.WithContext(context.WithValue(r.Context(), greApplyDigestKey{}, digest))
			}
		}
	}
	if err != nil {
		var maxBytes *http.MaxBytesError
		if errors.As(err, &maxBytes) {
			writeError(w, http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", fmt.Sprintf("request body exceeds %d bytes", maxRequestBodyBytes))
		} else {
			writeError(w, http.StatusBadRequest, "INVALID_BODY", err.Error())
		}
	}
	return r, err
}
