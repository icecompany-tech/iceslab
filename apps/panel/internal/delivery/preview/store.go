package preview

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/publicsub"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/subpage"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

const ticketPrefix = "sub:preview:"
const expiresInSeconds = 900
const ticketTTL = expiresInSeconds * time.Second

// Config distinguishes the origin that serves preview HTML from the origin
// shown in the synthetic subscription URL inside that HTML.
type Config struct {
	PanelOrigin        string
	SubscriptionOrigin string
	PathPrefix         string
}

type Service struct {
	redis        redis.Cmdable
	readSettings func(context.Context) (*snapshot.PublicSettings, *snapshot.PageSettings, error)
	now          func() time.Time
	cfg          Config
}

// New builds the preview service using the app's stores. A stand without a
// configured public panel origin can still serve the rest of the operator API.
func New(pool *pgxpool.Pool, cache *redis.Client, cfg Config) (*Service, error) {
	return newService(cache, func(ctx context.Context) (*snapshot.PublicSettings, *snapshot.PageSettings, error) {
		return snapshot.ReadPreviewSettings(ctx, pool)
	}, time.Now, cfg)
}

func newService(cache redis.Cmdable, reader func(context.Context) (*snapshot.PublicSettings, *snapshot.PageSettings, error), now func() time.Time, cfg Config) (*Service, error) {
	for _, raw := range []string{cfg.PanelOrigin, cfg.SubscriptionOrigin} {
		if raw == "" {
			continue
		}
		parsed, err := url.Parse(raw)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" ||
			parsed.RawQuery != "" || parsed.Fragment != "" || parsed.ForceQuery || parsed.User != nil ||
			strings.IndexAny(raw, "?#\\\r\n\t") >= 0 {
			return nil, errors.New("invalid subscription preview origin")
		}
	}
	cfg.PanelOrigin = strings.TrimSuffix(cfg.PanelOrigin, "/")
	cfg.SubscriptionOrigin = strings.TrimSuffix(cfg.SubscriptionOrigin, "/")
	if cfg.SubscriptionOrigin == "" {
		cfg.SubscriptionOrigin = cfg.PanelOrigin
	}
	if cfg.PathPrefix == "" {
		cfg.PathPrefix = "/sub"
	}
	if !strings.HasPrefix(cfg.PathPrefix, "/") || strings.HasPrefix(cfg.PathPrefix, "//") ||
		strings.HasSuffix(cfg.PathPrefix, "/") || strings.IndexAny(cfg.PathPrefix, "?#\\\r\n\t") >= 0 {
		return nil, errors.New("invalid subscription preview path prefix")
	}
	return &Service{redis: cache, readSettings: reader, now: now, cfg: cfg}, nil
}

type ticketReply struct {
	URL              string `json:"url"`
	ExpiresInSeconds int    `json:"expiresInSeconds"`
}

func (s *Service) issue(ctx context.Context, data ticket) (ticketReply, error) {
	if s.cfg.PanelOrigin == "" {
		return ticketReply{}, &httpjson.Answer{Status: 503, Body: map[string]any{
			"error": "PREVIEW_UNAVAILABLE", "message": "Panel public URL is not configured",
		}}
	}
	if data.State == "" {
		data.State = "active"
	}
	id, err := uuid.NewRandom()
	if err != nil {
		return ticketReply{}, errInternal()
	}
	raw, err := json.Marshal(data)
	if err != nil || s.redis.Set(ctx, ticketPrefix+id.String(), raw, ticketTTL).Err() != nil {
		return ticketReply{}, errInternal()
	}
	href := s.cfg.PanelOrigin + renderPrefix + id.String()
	if data.Lang != "" {
		href += "?lang=" + data.Lang
	}
	return ticketReply{URL: href, ExpiresInSeconds: expiresInSeconds}, nil
}

// takeOverride applies a nullable draft field over its saved value.
func takeOverride[T any](d *map[string]any, field string, saved T) T {
	if d != nil {
		if input, present := (*d)[field]; present {
			value, _ := input.(T)
			return value
		}
	}
	return saved
}

func previewCopy(text *snapshot.PageLocalizedText) *subpage.LocalizedText {
	if text == nil {
		return nil
	}
	return &subpage.LocalizedText{RU: text.RU, EN: text.EN}
}

func previewTexts(texts *snapshot.PageDeadTexts) *subpage.DeadTexts {
	if texts == nil {
		return nil
	}
	return &subpage.DeadTexts{Expired: previewCopy(texts.Expired), Limited: previewCopy(texts.Limited), Disabled: previewCopy(texts.Disabled)}
}

func (s *Service) render(ctx context.Context, id, visitorLang string) (string, error) {
	raw, err := s.redis.Get(ctx, ticketPrefix+id).Result()
	if errors.Is(err, redis.Nil) {
		return "", &httpjson.Answer{Status: 404, Body: map[string]any{
			"error": "NOT_FOUND", "message": "Preview link expired",
		}}
	}
	if err != nil || s.cfg.SubscriptionOrigin == "" {
		return "", errInternal()
	}
	data, err := parseStoredTicket(raw)
	if err != nil {
		return "", err
	}
	public, page, err := s.readSettings(ctx)
	if err != nil {
		return "", errInternal()
	}
	var savedTitle string
	if public.ProfileTitle != nil {
		savedTitle = *public.ProfileTitle
	}
	var savedApps []string
	if page.AppIDs != nil {
		savedApps = *page.AppIDs
	}
	apps := takeOverride(data.Draft, keyApps, savedApps)
	var selected *[]string
	if apps != nil {
		selected = &apps
	}
	title := firstText(takeOverride(data.Draft, keyTitle, savedTitle), public.BrandName, "Iceslab")
	locale := firstText(visitorLang, data.Lang, takeOverride(data.Draft, keyLocale, page.PageLocale), page.DefaultLocale, "ru")

	now := s.now().UTC()
	days, used := 82, int64(118<<30)
	const day = 24 * time.Hour
	status := firstText(data.State, "active")
	switch status {
	case "expiring":
		status, days = "active", 3
	case "expired":
		days = -5
	case "limited":
		used = 200 << 30
	}
	expiry := now.Add(time.Duration(days) * day)
	limit := int64(200 << 30)
	view := subpage.View{
		BrandTitle: title, Lang: locale,
		SubURL:     s.cfg.SubscriptionOrigin + s.cfg.PathPrefix + "/preview-token",
		SupportURL: publicsub.NormalizeSupportURL(public.SupportURL),
		Now:        now, AppIDs: selected, DeadTexts: takeOverride(data.Draft, keyDead, previewTexts(page.DeadTexts)),
		User: subpage.User{Username: "preview", Status: status, ExpireAt: &expiry, TrafficLimitBytes: &limit, TrafficUsedBytes: used},
	}
	if status != "active" {
		return subpage.Stopped(view), nil
	}
	view.Protocols = []string{"xray", "hysteria", "shadowsocks"}
	html, err := subpage.Active(view)
	if err != nil {
		return "", errInternal()
	}
	return html, nil
}

func firstText(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func errInternal() *httpjson.Answer {
	return &httpjson.Answer{Status: 500, Body: map[string]any{"error": "INTERNAL_ERROR", "message": "Internal server error"}}
}
