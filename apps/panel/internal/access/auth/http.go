package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"time"
	"unicode/utf16"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/gate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

// StatusOf is the HTTP status of the check's refusal (codex, rule 19: only here).
func StatusOf(r *kernel.Refusal) int {
	switch r.Code {
	case CodeInternal:
		return http.StatusInternalServerError
	case CodeForbidden:
		return http.StatusForbidden
	case CodeUnavailable:
		return http.StatusServiceUnavailable
	default:
		return http.StatusUnauthorized
	}
}

// sessionCookie is the old backend's cookie (app.ts:299).
const sessionCookie = "iceslab_auth"

// CredentialsOf reads what a request brought.
func CredentialsOf(r *http.Request) Credentials {
	c := Credentials{Authorization: r.Header.Get("Authorization")}
	if cookie, err := r.Cookie(sessionCookie); err == nil {
		c.Cookie = cookie.Value
		// @fastify/cookie decodes values; a JWT has nothing to decode, but a
		// cookie that does not decode is the old backend's to refuse the same way.
		if decoded, err := url.PathUnescape(cookie.Value); err == nil {
			c.Cookie = decoded
		}
	}
	return c
}

// SessionHTTPOptions connects the existing client IP and subscription settings
// readers to the standalone operator endpoints.
type SessionHTTPOptions struct {
	ClientIP     func(*http.Request) string
	PublicOrigin func(context.Context) (string, error)
	PathPrefix   string
	SecureCookie bool
}

// Register installs only the operator session endpoints on the supplied mux.
func (s *Sessions) Register(mux *http.ServeMux, opt SessionHTTPOptions) []string {
	routes := []struct {
		pattern string
		handle  http.HandlerFunc
	}{
		{"GET /api/auth/status", func(w http.ResponseWriter, r *http.Request) { s.sessionStatus(w, r, opt) }},
		{"POST /api/auth/login", func(w http.ResponseWriter, r *http.Request) { s.sessionLogin(w, r, opt) }},
		{"POST /api/auth/logout", func(w http.ResponseWriter, r *http.Request) { s.sessionLogout(w, r, opt) }},
		{"GET /api/auth/me", s.sessionMe},
		{"POST /api/auth/register", func(w http.ResponseWriter, r *http.Request) { s.sessionRegister(w, r, opt) }},
		{"PUT /api/auth/password", func(w http.ResponseWriter, r *http.Request) { s.sessionPassword(w, r, opt) }},
		{"GET /api/auth/2fa/status", s.sessionTOTPStatus},
		{"POST /api/auth/2fa/setup", s.sessionTOTPSetup},
		{"POST /api/auth/2fa/enable", func(w http.ResponseWriter, r *http.Request) { s.sessionTOTPToggle(w, r, true) }},
		{"POST /api/auth/2fa/disable", func(w http.ResponseWriter, r *http.Request) { s.sessionTOTPToggle(w, r, false) }},
	}
	patterns := make([]string, 0, len(routes))
	for _, route := range routes {
		mux.HandleFunc(route.pattern, route.handle)
		patterns = append(patterns, route.pattern)
	}
	return patterns
}

type publicOperator struct {
	ID        uuid.UUID `json:"id"`
	Username  string    `json:"username"`
	Role      string    `json:"role"`
	CreatedAt string    `json:"createdAt"`
	UpdatedAt string    `json:"updatedAt"`
}

func operatorDTO(operator operatorProfile) publicOperator {
	return publicOperator{ID: operator.id, Username: operator.username, Role: operator.role,
		CreatedAt: httpjson.ISO(operator.createdAt), UpdatedAt: httpjson.ISO(operator.updatedAt)}
}

func (s *Sessions) sessionStatus(w http.ResponseWriter, r *http.Request, opt SessionHTTPOptions) {
	if !gate.CountRoute(w, r) {
		return
	}
	ctx := r.Context()
	open, err := s.store.operatorRegistrationOpen(ctx)
	if err != nil || opt.PublicOrigin == nil {
		writeSessionRefusal(w, http.StatusInternalServerError, refuseStoreError())
		return
	}
	origin, err := opt.PublicOrigin(ctx)
	if err != nil || origin == "" {
		writeSessionRefusal(w, http.StatusInternalServerError, refuseStoreError())
		return
	}
	prefix := opt.PathPrefix
	if prefix == "" {
		prefix = "/sub"
	}
	type enabled struct {
		Enabled bool `json:"enabled"`
	}
	type statusDTO struct {
		Authentication struct {
			Password enabled `json:"password"`
		} `json:"authentication"`
		Registration enabled `json:"registration"`
		Panel        struct {
			PublicURL              string `json:"publicUrl"`
			SubscriptionPathPrefix string `json:"subscriptionPathPrefix"`
		} `json:"panel"`
	}
	var result statusDTO
	result.Authentication.Password.Enabled = true
	result.Registration.Enabled = open
	result.Panel.PublicURL, result.Panel.SubscriptionPathPrefix = origin, prefix
	httpjson.Write(w, http.StatusOK, result)
}

func (s *Sessions) sessionLogin(w http.ResponseWriter, r *http.Request, opt SessionHTTPOptions) {
	ctx := r.Context()
	peer, key := loginPeer(r, opt.ClientIP)
	if !s.allowOperatorRoute(w, r, "POST/api/auth/login", key, loginPerMinute, time.Minute) {
		return
	}

	input, refusal, status := readLoginInput(r)
	if refusal != nil {
		writeSessionRefusal(w, status, refusal)
		return
	}
	admin, token, refusal, err := s.login(ctx, input, peer, key)
	if err != nil {
		writeSessionRefusal(w, http.StatusInternalServerError, refuseStoreError())
		return
	}
	if refusal != nil {
		status = http.StatusUnauthorized
		if refusal.Code == accountLocked {
			status = http.StatusTooManyRequests
			if retryAfter, ok := refusal.Fields["retryAfterSeconds"].(int64); ok {
				w.Header().Set("Retry-After", strconv.FormatInt(retryAfter, 10))
			}
		}
		writeSessionRefusal(w, status, refusal)
		return
	}
	cookie := operatorCookie(opt.SecureCookie)
	cookie.Value, cookie.MaxAge = token, 86400
	http.SetCookie(w, &cookie)
	httpjson.Write(w, http.StatusOK, struct {
		Admin publicOperator `json:"admin"`
		Token string         `json:"token"`
	}{operatorDTO(admin), token})
}

func loginPeer(r *http.Request, resolver func(*http.Request) string) (netip.Addr, string) {
	addr, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		addr = r.RemoteAddr
	}
	if resolver != nil {
		addr = resolver(r)
	}
	ip, err := netip.ParseAddr(addr)
	if err != nil {
		return netip.Addr{}, "unknown"
	}
	return ip.Unmap().WithZone(""), addr
}

func readOperatorObject(r *http.Request) (map[string]any, *kernel.Refusal, int) {
	raw, refused := httpjson.ReadRequestBody(r)
	if refused != nil {
		code, _ := refused.Body["error"].(string)
		message, _ := refused.Body["message"].(string)
		return nil, kernel.Refuse(code, message), refused.Status
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		_, absent := raw.(httpjson.AbsentBody)
		return nil, loginIssues([]map[string]any{invalidLoginType(nil, "object", raw, !absent)}), http.StatusBadRequest
	}
	return obj, nil, 0
}

func acceptSessionBody(w http.ResponseWriter, r *http.Request) bool {
	if _, refused := httpjson.ReadRequestBody(r); refused != nil {
		httpjson.Write(w, refused.Status, refused.Body)
		return false
	}
	return true
}

func readLoginInput(r *http.Request) (loginInput, *kernel.Refusal, int) {
	obj, refusal, status := readOperatorObject(r)
	if refusal != nil {
		return loginInput{}, refusal, status
	}
	var issues []map[string]any
	required := func(name, label string) string {
		v, present := obj[name]
		value, ok := v.(string)
		switch {
		case !ok:
			issues = append(issues, invalidLoginType([]string{name}, "string", v, present))
		case value == "":
			issues = append(issues, map[string]any{"origin": "string", "code": "too_small", "minimum": 1,
				"inclusive": true, "path": []string{name}, "message": label + " is required"})
		}
		return value
	}
	in := loginInput{username: required("username", "Username"), password: required("password", "Password")}
	if value, present := obj["totpCode"]; present {
		code, ok := value.(string)
		if !ok {
			issues = append(issues, invalidLoginType([]string{"totpCode"}, "string", value, true))
		} else if !operatorCodePattern.MatchString(code) {
			issues = append(issues, map[string]any{"origin": "string", "code": "invalid_format", "format": "regex",
				"pattern": "/^\\d{6}$/", "path": []string{"totpCode"},
				"message": "Invalid string: must match pattern /^\\d{6}$/"})
		} else {
			in.code = code
		}
	}
	if len(issues) != 0 {
		return loginInput{}, loginIssues(issues), http.StatusBadRequest
	}
	return in, nil, 0
}

var operatorCodePattern = regexp.MustCompile(`^[0-9]{6}$`)
var operatorLogoutBearer = regexp.MustCompile(`(?i)^Bearer\s+(\S+)$`)

func invalidLoginType(path []string, want string, value any, present bool) map[string]any {
	got := "undefined"
	if present {
		switch value.(type) {
		case nil:
			got = "null"
		case map[string]any:
			got = "object"
		case []any:
			got = "array"
		case bool:
			got = "boolean"
		case json.Number, float64:
			got = "number"
		case string:
			got = "string"
		}
	}
	if path == nil {
		path = []string{}
	}
	return map[string]any{"expected": want, "code": "invalid_type", "path": path,
		"message": "Invalid input: expected " + want + ", received " + got}
}

func loginIssues(issues []map[string]any) *kernel.Refusal {
	return &kernel.Refusal{Code: httpjson.CodeInvalidInput, Message: "Invalid input", Fields: map[string]any{"issues": issues}}
}

func (s *Sessions) sessionLogout(w http.ResponseWriter, r *http.Request, opt SessionHTTPOptions) {
	if !gate.CountRoute(w, r) || !acceptSessionBody(w, r) {
		return
	}
	credentials := CredentialsOf(r)
	var bearer string
	if match := operatorLogoutBearer.FindStringSubmatch(credentials.Authorization); len(match) == 2 {
		bearer = match[1]
	}
	if err := s.signOut(r.Context(), bearer, credentials.Cookie); err != nil {
		writeSessionRefusal(w, http.StatusInternalServerError, refuseStoreError())
		return
	}
	clearOperatorCookie(w, opt.SecureCookie)
	w.WriteHeader(http.StatusNoContent)
}

func operatorCookie(secure bool) http.Cookie {
	return http.Cookie{Name: sessionCookie, Path: "/", HttpOnly: true, Secure: secure, SameSite: http.SameSiteStrictMode}
}

func (s *Sessions) sessionMe(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	principal, refusal := s.verifier.Verify(ctx, CredentialsOf(r))
	if refusal != nil {
		writeSessionRefusal(w, StatusOf(refusal), refusal)
		return
	}
	if !gate.CountRoute(w, r) {
		return
	}
	if _, refusal := AuthorizeRoute(principal, r.Method, "/api/auth/me"); refusal != nil {
		writeSessionRefusal(w, StatusOf(refusal), refusal)
		return
	}
	id, err := uuid.Parse(principal.AdminID)
	if err != nil {
		writeSessionRefusal(w, http.StatusNotFound, kernel.Refuse("NOT_FOUND", "Admin not found"))
		return
	}
	admin, found, err := s.store.operatorProfile(ctx, id)
	if err != nil {
		writeSessionRefusal(w, http.StatusInternalServerError, refuseStoreError())
		return
	}
	if !found {
		writeSessionRefusal(w, http.StatusNotFound, kernel.Refuse("NOT_FOUND", "Admin not found"))
		return
	}
	dto := operatorDTO(admin)
	if principal.Token != nil {
		httpjson.Write(w, http.StatusOK, dto)
		return
	}
	at, err := s.cfg.LastSuccessfulLogin(ctx, id)
	if err != nil {
		s.verifier.report("read last successful operator sign-in", err)
		httpjson.Write(w, http.StatusOK, dto)
		return
	}
	var last *string
	if at != nil {
		last = new(httpjson.ISO(*at))
	}
	httpjson.Write(w, http.StatusOK, struct {
		publicOperator
		LastSuccessfulLoginAt *string `json:"lastSuccessfulLoginAt"`
	}{dto, last})
}

func writeSessionRefusal(w http.ResponseWriter, status int, r *kernel.Refusal) {
	body := map[string]any{"error": r.Code, "message": r.Message}
	for key, value := range r.Fields {
		body[key] = value
	}
	httpjson.Write(w, status, body)
}

func (s *Sessions) allowOperatorRoute(w http.ResponseWriter, r *http.Request, route, peer string, limit int64, window time.Duration) bool {
	rate, err := s.store.operatorRouteRate(r.Context(), route, peer, limit, window)
	if err != nil {
		writeSessionRefusal(w, http.StatusInternalServerError, refuseStoreError())
		return false
	}
	w.Header().Set("X-RateLimit-Limit", strconv.FormatInt(limit, 10))
	w.Header().Set("X-RateLimit-Remaining", strconv.FormatInt(rate.remaining, 10))
	w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(rate.reset, 10))
	if !rate.refused {
		return true
	}
	delay := fmt.Sprintf("%d seconds", rate.reset)
	switch {
	case rate.reset == 1:
		delay = "1 second"
	case rate.reset == 60:
		delay = "1 minute"
	case rate.reset > 60 && rate.reset%60 == 0:
		delay = fmt.Sprintf("%d minutes", rate.reset/60)
	}
	writeOperatorRouteError(w, http.StatusTooManyRequests, &kernel.Refusal{
		Code: "RATE_LIMITED", Message: "Rate limit exceeded, retry in " + delay,
		Fields: map[string]any{"retryAfterSeconds": rate.reset},
	})
	return false
}

func writeOperatorRouteError(w http.ResponseWriter, status int, refusal *kernel.Refusal) {
	if wait, ok := refusal.Fields["retryAfterSeconds"].(int64); ok {
		w.Header().Set("Retry-After", strconv.FormatInt(wait, 10))
	}
	writeSessionRefusal(w, status, refusal)
}

func (s *Sessions) sessionOperator(w http.ResponseWriter, r *http.Request) (operatorLogin, bool) {
	ctx := r.Context()
	principal, refusal := s.verifier.Verify(ctx, CredentialsOf(r))
	if refusal != nil {
		writeSessionRefusal(w, StatusOf(refusal), refusal)
		return operatorLogin{}, false
	}
	if principal.Token != nil {
		writeSessionRefusal(w, http.StatusForbidden, kernel.Refuse("FORBIDDEN", "API tokens cannot manage 2FA, log in as admin"))
		return operatorLogin{}, false
	}
	id, err := uuid.Parse(principal.AdminID)
	if err != nil {
		writeSessionRefusal(w, http.StatusUnauthorized, kernel.Refuse("UNAUTHORIZED", "Admin no longer exists"))
		return operatorLogin{}, false
	}
	row, found, err := s.store.operatorCredentials(ctx, id)
	if err != nil {
		writeSessionRefusal(w, http.StatusInternalServerError, refuseStoreError())
		return operatorLogin{}, false
	}
	if !found {
		writeSessionRefusal(w, http.StatusUnauthorized, kernel.Refuse("UNAUTHORIZED", "Admin no longer exists"))
		return operatorLogin{}, false
	}
	return row, true
}

type operatorForm struct {
	values map[string]any
	issues []map[string]any
}

func (f *operatorForm) string(name string, optional bool) (string, bool) {
	v, exists := f.values[name]
	if optional && !exists {
		return "", false
	}
	value, ok := v.(string)
	if !ok {
		f.issues = append(f.issues, invalidLoginType([]string{name}, "string", v, exists))
	}
	return value, ok
}

func (f *operatorForm) length(name, value string, minSize, maxSize int, minMessage string) {
	size := len(utf16.Encode([]rune(value)))
	switch {
	case size < minSize:
		if minMessage == "" {
			minMessage = fmt.Sprintf("Too small: expected string to have >=%d characters", minSize)
		}
		f.issues = append(f.issues, map[string]any{"origin": "string", "code": "too_small", "minimum": minSize,
			"inclusive": true, "path": []string{name}, "message": minMessage})
	case maxSize > 0 && size > maxSize:
		f.issues = append(f.issues, map[string]any{"origin": "string", "code": "too_big", "maximum": maxSize,
			"inclusive": true, "path": []string{name}, "message": fmt.Sprintf("Too big: expected string to have <=%d characters", maxSize)})
	}
}

func (f *operatorForm) pattern(name, value string, pattern *regexp.Regexp, display, message string) {
	if pattern.MatchString(value) {
		return
	}
	if message == "" {
		message = "Invalid string: must match pattern " + display
	}
	f.issues = append(f.issues, map[string]any{"origin": "string", "code": "invalid_format", "format": "regex",
		"pattern": display, "path": []string{name}, "message": message})
}

func (f *operatorForm) check(w http.ResponseWriter) bool {
	if len(f.issues) == 0 {
		return true
	}
	writeSessionRefusal(w, http.StatusBadRequest, loginIssues(f.issues))
	return false
}

func readOperatorForm(w http.ResponseWriter, r *http.Request) (operatorForm, bool) {
	obj, refusal, status := readOperatorObject(r)
	if refusal != nil {
		writeSessionRefusal(w, status, refusal)
		return operatorForm{}, false
	}
	return operatorForm{values: obj}, true
}

var operatorUsernamePattern = regexp.MustCompile("^[a-zA-Z0-9_-]+$")

func (s *Sessions) sessionRegister(w http.ResponseWriter, r *http.Request, opt SessionHTTPOptions) {
	_, peer := loginPeer(r, opt.ClientIP)
	if !s.allowOperatorRoute(w, r, "POST/api/auth/register", peer, 3, 5*time.Minute) {
		return
	}
	form, ok := readOperatorForm(w, r)
	if !ok {
		return
	}
	username, ok := form.string("username", false)
	if ok {
		form.length("username", username, 3, 64, "")
		form.pattern("username", username, operatorUsernamePattern, "/^[a-zA-Z0-9_-]+$/", "")
	}
	password, ok := form.string("password", false)
	if ok {
		form.length("password", password, 8, 128, "Password must be at least 8 characters")
	}
	if !form.check(w) {
		return
	}
	admin, refusal, err := s.registerOperator(r.Context(), username, password)
	switch {
	case err != nil:
		writeSessionRefusal(w, http.StatusInternalServerError, refuseStoreError())
	case refusal != nil:
		status := http.StatusForbidden
		if refusal.Code == "CONFLICT" {
			status = http.StatusConflict
		}
		writeSessionRefusal(w, status, refusal)
	default:
		httpjson.Write(w, http.StatusCreated, operatorDTO(admin))
	}
}

func (s *Sessions) sessionTOTPStatus(w http.ResponseWriter, r *http.Request) {
	admin, ok := s.sessionOperator(w, r)
	if ok && gate.CountRoute(w, r) {
		httpjson.Write(w, http.StatusOK, struct {
			Enabled bool `json:"enabled"`
		}{admin.totpEnabled})
	}
}

func (s *Sessions) sessionTOTPSetup(w http.ResponseWriter, r *http.Request) {
	admin, ok := s.sessionOperator(w, r)
	if !ok || !gate.CountRoute(w, r) || !acceptSessionBody(w, r) {
		return
	}
	setup, refusal, err := s.prepareOperatorTOTP(r.Context(), admin.profile.id)
	if writeTOTPError(w, refusal, err) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpjson.Write(w, http.StatusOK, setup)
}

func (s *Sessions) sessionTOTPToggle(w http.ResponseWriter, r *http.Request, enabled bool) {
	admin, ok := s.sessionOperator(w, r)
	if !ok || !gate.CountRoute(w, r) {
		return
	}
	form, ok := readOperatorForm(w, r)
	if !ok {
		return
	}
	code, ok := form.string("code", false)
	if ok {
		form.pattern("code", code, operatorCodePattern, "/^\\d{6}$/", "A 6-digit code is required")
	}
	if !form.check(w) {
		return
	}
	refusal, err := s.toggleOperatorTOTP(r.Context(), admin, code, enabled)
	if writeTOTPError(w, refusal, err) {
		return
	}
	httpjson.Write(w, http.StatusOK, struct {
		OK      bool `json:"ok"`
		Enabled bool `json:"enabled"`
	}{true, enabled})
}

func writeTOTPError(w http.ResponseWriter, refusal *kernel.Refusal, err error) bool {
	switch {
	case err != nil:
		writeSessionRefusal(w, http.StatusInternalServerError, refuseStoreError())
	case refusal != nil:
		status := http.StatusConflict
		switch refusal.Code {
		case invalidTOTP:
			status = http.StatusBadRequest
		case accountLocked:
			status = http.StatusTooManyRequests
		}
		writeOperatorRouteError(w, status, refusal)
	default:
		return false
	}
	return true
}

func (s *Sessions) sessionPassword(w http.ResponseWriter, r *http.Request, opt SessionHTTPOptions) {
	admin, ok := s.sessionOperator(w, r)
	if !ok {
		return
	}
	_, peer := loginPeer(r, opt.ClientIP)
	if !s.allowOperatorRoute(w, r, "PUT/api/auth/password", peer, 5, time.Minute) {
		return
	}
	form, ok := readOperatorForm(w, r)
	if !ok {
		return
	}
	current, ok := form.string("currentPassword", false)
	if ok {
		form.length("currentPassword", current, 1, 0, "Current password is required")
	}
	next, ok := form.string("newPassword", false)
	if ok {
		form.length("newPassword", next, 8, 128, "Password must be at least 8 characters")
	}
	code, ok := form.string("totpCode", true)
	if ok {
		form.pattern("totpCode", code, operatorCodePattern, "/^\\d{6}$/", "")
	}
	if !form.check(w) {
		return
	}
	token, _ := lookupToken(CredentialsOf(r))
	signed, err := verifyHS256(token, s.verifier.secret, s.verifier.clock.Now())
	if err != nil {
		writeSessionRefusal(w, http.StatusUnauthorized, kernel.Refuse("UNAUTHORIZED", "Invalid or expired token"))
		return
	}
	ttl := signed.Exp - signed.Iat
	var lifetime time.Duration
	if signed.HasExp && signed.Iat > 0 && ttl > 0 && ttl <= float64((1<<63-1)/int64(time.Second))-60 {
		lifetime = time.Duration(ttl) * time.Second
	}
	refusal, err := s.updateOperatorPassword(r.Context(), admin, operatorPasswordInput{current, next, code}, peer, lifetime)
	if err != nil {
		writeSessionRefusal(w, http.StatusInternalServerError, refuseStoreError())
		return
	}
	if refusal != nil {
		status := http.StatusForbidden
		switch refusal.Code {
		case "PASSWORD_UNCHANGED":
			status = http.StatusBadRequest
		case accountLocked:
			status = http.StatusTooManyRequests
		}
		writeOperatorRouteError(w, status, refusal)
		return
	}
	clearOperatorCookie(w, opt.SecureCookie)
	w.WriteHeader(http.StatusNoContent)
}

func clearOperatorCookie(w http.ResponseWriter, secure bool) {
	cookie := operatorCookie(secure)
	cookie.MaxAge, cookie.Expires = -1, time.Unix(0, 0).UTC()
	http.SetCookie(w, &cookie)
}
