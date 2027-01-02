package app

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/views/dashboard"
)

type statusObserver struct {
	http.ResponseWriter
	status int
}

func (w *statusObserver) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *statusObserver) WriteHeader(code int) {
	if (code >= 200 || code == 101) && w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}
func (w *statusObserver) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(p)
	if err != nil {
		return n, fmt.Errorf("write HTTP response: %w", err)
	}
	return n, nil
}

func measureDashboard(stats *dashboard.Windows, routes *Shadow, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pattern := routes.router(r).Handler(r)
		_, path, matched := strings.Cut(pattern, " ")
		// Redirect and unmatched paths can contain user input. Only an exact
		// registered template may become a label.
		if !matched || !routes.patterns[path] || !strings.HasPrefix(path, "/api/") || path == dashboard.StatsPath {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		observed := &statusObserver{ResponseWriter: w}
		next.ServeHTTP(observed, r)
		code := observed.status
		if code == 0 {
			code = http.StatusOK
		}
		label := strings.ReplaceAll(strings.ReplaceAll(path, "{", ":"), "}", "")
		stats.Observe(r.Method+" "+label, code, time.Since(start), time.Now())
	})
}
