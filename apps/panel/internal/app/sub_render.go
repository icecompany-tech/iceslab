package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/mtls"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
)

func subPuller(cfg settings.Sub, logger *slog.Logger) (*mirror.Mirror, *mirror.Puller, error) {
	client, err := subClient(cfg)
	if err != nil {
		return nil, nil, err
	}
	held := mirror.New(kernel.SystemClock{})
	return held, mirror.NewPuller(client, cfg.SnapshotURL, held, logger), nil
}

func subClient(cfg settings.Sub) (*http.Client, error) {
	tlsConfig, err := mtls.Client(cfg.CertFile, cfg.KeyFile, cfg.CAFile)
	if err != nil {
		return nil, fmt.Errorf("mTLS: %w", err)
	}
	client := &http.Client{
		Timeout:       snapshotHold + 30*time.Second,
		Transport:     &http.Transport{TLSClientConfig: tlsConfig, DisableCompression: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return client, nil
}

// RenderSub reads one token from stdin and writes just the client body to stdout.
// This is an operator-side comparison using the sub role's existing mTLS identity.
func RenderSub(ctx context.Context, cfg settings.Sub, format string, in io.Reader, out io.Writer, logger *slog.Logger) error {
	return RenderClientRequest(ctx, cfg, mirror.ClientRequest{Format: format}, in, out, logger)
}

func RenderClientRequest(ctx context.Context, cfg settings.Sub, request mirror.ClientRequest, in io.Reader, out io.Writer, logger *slog.Logger) error {
	const maxToken = 256
	line, err := io.ReadAll(io.LimitReader(in, maxToken+3))
	if err != nil {
		return errors.New("could not read subscription token")
	}
	line = bytes.TrimSuffix(line, []byte("\n"))
	line = bytes.TrimSuffix(line, []byte("\r"))
	if len(line) == 0 || len(line) > maxToken || bytes.ContainsAny(line, "\r\n") {
		return errors.New("expected one subscription token on stdin")
	}
	held, puller, err := subPuller(cfg, logger)
	if err != nil {
		return err
	}
	if err := puller.Once(ctx); err != nil {
		return fmt.Errorf("pull subscription snapshot: %w", err)
	}
	if held.Fingerprint() == "" {
		return mirror.ErrCatalogUnavailable
	}
	body, err := held.RequestBody(string(line), request)
	if err != nil {
		return fmt.Errorf("build client body: %w", err)
	}
	if _, err = io.WriteString(out, body); err != nil {
		return fmt.Errorf("write subscription: %w", err)
	}
	return nil
}
