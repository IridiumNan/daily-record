package web

import (
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"daily-record/internal/store"
)

// Server renders the application.
type Server struct {
	store  *store.Store
	logger *slog.Logger
	now    func() time.Time

	templates map[string]*template.Template
	fragments *fragmentCache
	handler   http.Handler
}

// New builds a server, parses templates and pre-renders every form fragment.
func New(st *store.Store, logger *slog.Logger) (*Server, error) {
	if st == nil {
		return nil, errors.New("store is nil")
	}
	if logger == nil {
		logger = slog.Default()
	}
	s := &Server{
		store:     st,
		logger:    logger,
		now:       time.Now,
		fragments: newFragmentCache(),
	}
	templates, err := loadTemplates()
	if err != nil {
		return nil, err
	}
	s.templates = templates
	for _, form := range st.AllForms() {
		body, err := renderFields(form, nil)
		if err != nil {
			return nil, fmt.Errorf("预渲染表单 %q 失败: %w", form.ID, err)
		}
		s.fragments.Set(form.ID, body)
	}
	s.handler = s.buildRoutes()
	return s, nil
}

// Handler returns the complete HTTP handler tree.
func (s *Server) Handler() http.Handler { return s.handler }

// Fragments exposes the number of cached form fragments (used by tests).
func (s *Server) Fragments() int { return s.fragments.Len() }

func (s *Server) buildRoutes() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /{$}", s.handleHome)
	mux.HandleFunc("GET /todo/done", s.handleDone)
	mux.HandleFunc("POST /todo/done", s.handleMethodNotAllowed)
	mux.HandleFunc("GET /todo/{index}", s.handleTodoGet)
	mux.HandleFunc("POST /todo/{index}", s.handleTodoPost)
	mux.HandleFunc("GET /forms", s.handleForms)
	mux.HandleFunc("GET /forms/new", s.handleNewForm)
	mux.HandleFunc("POST /forms/new", s.handleCreateForm)
	mux.HandleFunc("POST /forms/{id}/archive", s.handleArchive)
	mux.HandleFunc("GET /export/all.zip", s.handleExportAll)
	mux.HandleFunc("GET /export/{file}", s.handleExportOne)

	staticFS, err := fs.Sub(assets, "static")
	if err != nil {
		panic(err) // embedded filesystem, cannot fail
	}
	static := http.StripPrefix("/static/", http.FileServer(http.FS(staticFS)))
	mux.Handle("GET /static/", staticFiles(static))

	mux.HandleFunc("/", s.handleNotFound)
	return s.withMiddleware(mux)
}

func staticFiles(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=3600")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}

		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'; img-src 'self' data:; object-src 'none'")

		if crossSiteRequest(r) {
			s.renderError(w, http.StatusForbidden, "请求被拒绝", "跨站提交已被拒绝，请从应用页面重新提交。")
			return
		}

		defer func() {
			if rec := recover(); rec != nil {
				s.logger.Error("panic serving request", "panic", fmt.Sprint(rec), "method", r.Method, "path", r.URL.Path)
				if !sw.wroteHeader {
					http.Error(sw, "服务器内部错误", http.StatusInternalServerError)
				}
			}
			s.logger.Info("http",
				"method", r.Method,
				"path", r.URL.RequestURI(),
				"status", sw.status,
				"duration", time.Since(start).Round(time.Microsecond),
			)
		}()

		next.ServeHTTP(sw, r)
	})
}

type statusWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (w *statusWriter) WriteHeader(status int) {
	if w.wroteHeader {
		return
	}
	w.status = status
	w.wroteHeader = true
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// crossSiteRequest rejects state-changing browser requests whose Origin does
// not match the request host. Non-browser clients that send no Origin header
// (curl, scripts) are allowed, matching the "local personal tool" threat model.
func crossSiteRequest(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" || r.Header.Get("Sec-Fetch-Site") == "same-site" {
		return true
	}
	// Modern browsers also mark same-origin requests; trust that even when a
	// reverse proxy changes the Host header.
	if r.Header.Get("Sec-Fetch-Site") == "same-origin" {
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return true
	}
	return !strings.EqualFold(u.Host, r.Host)
}
