package app

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/journal"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/publicsub"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
)

type deviceLookup func(context.Context, devicePayload) (contract.HWIDCheck, error)

// publicPagePath is the sub role's browser and Iceshard data endpoint.
const publicPagePath = "/v1/subscriptions/"

type subscriptionHTTP struct {
	history        *journal.History
	prefix, origin string
	migration      *settings.HappMigration
	held           *mirror.Mirror
	queue          interface {
		Record(uuid.UUID, string, string, *string)
		Touch(uuid.UUID, string, string)
		Enroll(uuid.UUID, string, string, string)
	}
	countries *publicsub.CountryCache
	devices   devicePatterns
	check     deviceLookup
	clock     kernel.Clock
}

func (h subscriptionHTTP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	prefix := h.prefix
	if prefix == "" {
		prefix = "/sub"
	}
	h.serve(w, r, prefix+"/", false)
}

func (h subscriptionHTTP) servePageAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	h.serve(w, r, publicPagePath, true)
}

func (h subscriptionHTTP) serve(w http.ResponseWriter, r *http.Request, path string, pageAPI bool) {
	w.Header().Add("Vary", "Origin")
	// Use the escaped path so an encoded slash belongs to its own path parameter.
	tail, ok := strings.CutPrefix(r.URL.EscapedPath(), path)
	if !ok {
		http.NotFound(w, r)
		return
	}
	token, slug, hasSlug := strings.Cut(tail, "/")
	if token == "" || strings.Contains(slug, "/") || (hasSlug && (pageAPI || slug == "")) {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	token, err := url.PathUnescape(token)
	if err != nil {
		w.WriteHeader(400)
		return
	}
	if e := publicsub.ValidateToken(token); e != nil {
		e.Write(w)
		return
	}
	var client *string
	if hasSlug {
		decoded, err := url.PathUnescape(slug)
		if err != nil {
			w.WriteHeader(400)
			return
		}
		client = &decoded
	}
	q, e := publicsub.Parse(r, client)
	if e != nil {
		e.Write(w)
		return
	}
	pageRequest := q.HTML || pageAPI
	req := mirror.ClientRequest{Format: q.Format, Accept: q.Accept, UserAgent: q.UserAgent, Template: q.Template, Bundle: q.Bundle, Routing: q.Routing, Node: q.Node, Fragment: q.Fragment, Protocols: q.Protocols}
	if pageAPI {
		req.Accept = "text/html"
	}
	ip := ""
	if peer, err := netip.ParseAddrPort(r.RemoteAddr); err == nil {
		addr := peer.Addr().Unmap()
		ip = addr.String()
		if q.TopN > 0 {
			req.TopN = q.TopN
			// This listener accepts direct connections. Country forwarding belongs to an authenticated edge.
			req.ClientCountry = h.countries.Lookup(addr, "")
		}
	}
	p, err := h.held.PrepareSubscription(r.Context(), token, req)
	if err != nil {
		var refusal *kernel.Refusal
		if pageRequest && errors.As(err, &refusal) && refusal.Code == "NOT_FOUND" {
			h.missingPage(w, r, q, pageAPI)
			return
		}
		format := p.Format
		if format == "" {
			format = q.Format
		}
		writeSubscriptionError(w, err, format, q.Template)
		return
	}
	id, err := uuid.Parse(p.User.ID)
	if err != nil {
		subscriptionUnavailable(w)
		return
	}
	if q.HWID != "" {
		release := h.held.WatchSubscriptionDevice(&p, contract.HWIDDeviceHash(id, q.HWID))
		if release == nil {
			subscriptionUnavailable(w)
			return
		}
		defer release()
	}
	check, err := h.checkDevice(r.Context(), id, p, q)
	if errors.Is(err, users.ErrHWIDUnauthorized) {
		if pageRequest {
			h.missingPage(w, r, q, pageAPI)
			return
		}
		publicsub.NotFound().Write(w)
		return
	}
	if err != nil {
		subscriptionUnavailable(w)
		return
	}
	now := h.clock.Now()
	accessErr := h.held.RecheckSubscriptionAccess(p, now)
	var refusal *kernel.Refusal
	if accessErr != nil && (!errors.As(accessErr, &refusal) || refusal.Code != "FORBIDDEN") {
		if pageRequest && refusal != nil && refusal.Code == "NOT_FOUND" {
			h.missingPage(w, r, q, pageAPI)
			return
		}
		writeSubscriptionError(w, accessErr, p.Format, q.Template)
		return
	}
	var limit *int
	if check.Limit != nil {
		n := int(*check.Limit)
		limit = &n
	}
	publicsub.SetHWID(w.Header(), check.Active, limit)
	if check.Status == "denied" && limit != nil && (refusal == nil || refusal.Fields["reason"] != "REVOKED") {
		publicsub.HWIDDenied(check.Active, *limit).Write(w)
		return
	}
	if accessErr != nil {
		if reason, ok := refusal.Fields["reason"].(string); pageRequest && ok {
			h.subscriberPage(w, r, q, p, token, strings.ToLower(reason), pageAPI, now)
			return
		}
		writeSubscriptionError(w, accessErr, p.Format, q.Template)
		return
	}
	p, err = h.held.RefreshSubscription(p, now)
	if err != nil {
		writeSubscriptionError(w, err, p.Format, q.Template)
		return
	}
	if pageRequest {
		h.subscriberPage(w, r, q, p, token, "active", pageAPI, now)
		return
	}
	meta := p.PublicSettings()
	if meta == nil {
		subscriptionUnavailable(w)
		return
	}
	var agent *string
	if _, ok := r.Header["User-Agent"]; ok {
		agent = &q.UserAgent
	}
	generated := false
	record := func() { generated = true }
	body, err := p.RenderFile(now, record)
	// A publication may race either the render or durable staging. Use
	// at most one new snapshot across both points. Keep the same transfer.
	ready := func() bool {
		if h.held.CanPublish(p, now) {
			return true
		}
		now = h.clock.Now()
		next, refreshErr := h.held.RefreshSubscription(p, now)
		if refreshErr != nil {
			return false
		}
		p = next
		meta = p.PublicSettings()
		if meta == nil {
			return false
		}
		generated = false
		body, err = p.RenderFile(now, record)
		return h.held.CanPublish(p, now)
	}
	if !ready() {
		subscriptionUnavailable(w)
		return
	}
	// Preserve legacy render accounting, including HEAD, in RAM-only mode.
	if generated && h.history == nil {
		h.queue.Record(id, p.Format, ip, agent)
		setSubscriptionMetadata(w.Header(), meta, p.User, now)
	}
	if err != nil {
		var empty *mirror.ProtocolEmpty
		if errors.As(err, &empty) {
			comment, e := publicsub.EmptyNarrowing(p.Format, empty.Protocols, empty.Available)
			if e != nil {
				e.Write(w)
				return
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			if r.Method != http.MethodHead {
				_, _ = io.WriteString(w, comment)
			}
			return
		}
		writeSubscriptionError(w, err, p.Format, q.Template)
		return
	}
	var transfer *journal.Transfer
	if h.history != nil {
		if r.Method == http.MethodGet {
			transfer, err = h.history.Begin(id, p.Format, ip, agent)
			if err != nil {
				subscriptionUnavailable(w)
				return
			}
			defer transfer.Abort()
			if !ready() || err != nil {
				transfer.CancelBeforeWrite()
				subscriptionUnavailable(w)
				return
			}
		}
		setSubscriptionMetadata(w.Header(), meta, p.User, now)
	}
	node := ""
	if q.Node != nil {
		node = *q.Node
	}
	publicsub.SetFileHeaders(w.Header(), p.Format, p.User.Username, node, q.Download)
	if h.migration != nil {
		w.Header().Add("Vary", "User-Agent")
		if page := p.PageSettings(); page != nil {
			h.setHappMigration(w.Header(), r, page.PublicHost, token, client)
		}
	}
	if r.Method != http.MethodHead {
		if transfer != nil {
			transfer.WriteFile(w, body)
		} else {
			_, _ = io.WriteString(w, body)
		}
	}
}

func (h subscriptionHTTP) checkDevice(ctx context.Context, id uuid.UUID, p mirror.Prepared, q publicsub.Query) (contract.HWIDCheck, error) {
	roster := p.User.HWID
	var local contract.HWIDCheck
	var hash string
	var known bool
	var finishKnown func(bool, bool)
	var finishNew func(bool)
	family := h.devices.family(q.UserAgent)
	if roster != nil {
		local.Limit = roster.Limit
		if q.HWID == "" {
			local.Status = "disabled"
			return local, nil
		}
		local.Status = "allowed"
		if local.Limit != nil {
			local.Active = len(roster.DeviceHashes)
		}
		hash = contract.HWIDDeviceHash(id, q.HWID)
		_, known = slices.BinarySearch(roster.DeviceHashes, hash)
		// Keep the local Touch for known devices and let SubscriptionAccess report revocation.
		if known && (p.User.RevokedAt != nil || !h.held.RecheckKnownHWID(p.User.TokenSHA256, p.User.ID, hash)) {
			h.queue.Touch(id, hash, family)
			return local, nil
		}
	}
	if q.HWID != "" {
		if known {
			finishKnown = h.held.TrackKnownHWID(p.User.TokenSHA256, p.User.ID, hash)
		} else {
			if roster == nil {
				hash = contract.HWIDDeviceHash(id, q.HWID)
			}
			finishNew = h.held.TrackNewHWID(p.User.TokenSHA256, p.User.ID, hash)
		}
	}
	res, err := h.check(ctx, devicePayload{UserID: id, TokenHash: p.User.TokenSHA256, HWID: q.HWID, Family: family})
	allowed := err == nil && res.Status == "allowed" && res.Limit != nil && *res.Limit > 0
	if finishKnown != nil {
		finishKnown(allowed, res.Touched)
	}
	if finishNew != nil {
		finishNew(allowed)
	}
	if !errors.Is(err, errDeviceOffline) || roster == nil {
		return res, err
	}
	if known {
		h.queue.Touch(id, hash, family)
	} else {
		h.queue.Enroll(id, p.User.TokenSHA256, q.HWID, family)
	}
	return local, nil
}

func subscriptionUnavailable(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "5")
	httpjson.Write(w, http.StatusServiceUnavailable, map[string]string{"error": "SUBSCRIPTION_UNAVAILABLE", "message": "Subscription data is unavailable"})
}

func writeSubscriptionError(w http.ResponseWriter, err error, format string, template *string) {
	var r *kernel.Refusal
	if errors.As(err, &r) {
		if e := publicsub.FormatRefusal(r, format, template); e != nil {
			e.Write(w)
			return
		}
	}
	subscriptionUnavailable(w)
}
