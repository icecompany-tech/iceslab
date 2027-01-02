package app

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/certrotation"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type nodeCertificateRotateReply struct {
	Fingerprint string `json:"fingerprint"`
	NotAfter    string `json:"notAfter"`
}

// registerNodeCertificateRotate exposes the same safe sequence used by the
// scheduler: observe, issue, stage, confirm on a fresh connection, then save.
func registerNodeCertificateRotate(api huma.API, pool *pgxpool.Pool, transport *fleet.UserTransport) {
	type pathInput struct {
		ID string `path:"id"`
	}
	huma.Register(api, huma.Operation{
		OperationID: "rotateNodeCertificate", Method: http.MethodPost, Path: "/api/nodes/{id}/cert/rotate",
		Tags: []string{"nodes"},
	}, func(ctx context.Context, in *pathInput) (*nodeCertificateRotateReply, error) {
		id, err := uuid.Parse(in.ID)
		if err != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, kernel.Refuse("VALIDATION_ERROR", "invalid node id"))
		}
		rotator := certrotation.Rotator{Store: rotationStore{fleet.NewNodes(pool)}, Issuer: rotationIssuer{pool}, Agent: rotationAgent{transport}}
		fingerprint, notAfter, err := rotator.Rotate(ctx, id)
		if err != nil {
			return nil, rotateCertificateRefusal(err)
		}
		return &nodeCertificateRotateReply{Fingerprint: fingerprint, NotAfter: notAfter.UTC().Format(time.RFC3339Nano)}, nil
	})
}

func rotateCertificateRefusal(err error) error {
	status, code := http.StatusBadGateway, "CERT_UNREACHABLE"
	switch {
	case errors.Is(err, certrotation.ErrNotFound):
		status, code = http.StatusNotFound, "CERT_NODE_NOT_FOUND"
	case errors.Is(err, fleet.ErrAgentUnsupported):
		status, code = http.StatusConflict, "CERT_UPDATE_AGENT"
	case errors.Is(err, fleet.ErrAgentUnconfirmed):
		code = "CERT_UNCONFIRMED"
	}
	return createAnswer(status, code, "Certificate rotation failed")
}
