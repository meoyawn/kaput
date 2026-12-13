// Package server is the HTTP side: reports in, the dashboard's and the command line's API, and CI's uploads.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/meoyawn/kaput/api"
	"github.com/meoyawn/kaput/internal/store"
	"github.com/meoyawn/kaput/internal/symbols"
)

const (
	maxAPIBody    = 64 << 10
	headerTimeout = 10 * time.Second
	// A build's source map is tens of megabytes, from a CI runner.
	readTimeout = 5 * time.Minute
	idleTimeout = 2 * time.Minute
)

// Options configure a server.
type Options struct {
	// Data is the directory everything is kept in.
	Data string
	// Base is the public origin, such as https://errors.example.com.
	Base *url.URL
	// TrustProxy takes a caller's address from the last X-Forwarded-For entry.
	TrustProxy bool
	// Assets is the dashboard.
	Assets fs.FS
	Log    *slog.Logger
}

// Server serves everything.
type Server struct {
	options  Options
	store    *store.Store
	resolver *symbols.Resolver
	log      *slog.Logger
	limits   *limits
}

// New opens the data and prepares the server.
func New(ctx context.Context, options Options) (*Server, error) {
	opened, err := store.Open(ctx, options.Data)
	if err != nil {
		return nil, err
	}
	return &Server{
		options: options, store: opened, resolver: symbols.NewResolver(opened), log: options.Log, limits: newLimits(),
	}, nil
}

// Close closes the database.
func (s *Server) Close() error { return s.store.Close() }

// HTTP wraps the handler with timeouts.
func (s *Server) HTTP() *http.Server {
	return &http.Server{
		Handler: s.Handler(), ReadHeaderTimeout: headerTimeout, ReadTimeout: readTimeout, IdleTimeout: idleTimeout,
		ErrorLog: slog.NewLogLogger(s.log.Handler(), slog.LevelWarn),
	}
}

// Handler routes every request.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		respond(w, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /openapi.yaml", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/yaml")
		_, _ = w.Write(api.Document)
	})
	s.routeReports(mux)
	s.routeUploads(mux)
	mux.HandleFunc("/v1/", func(w http.ResponseWriter, _ *http.Request) {
		fail(w, http.StatusNotFound, "there is nothing here")
	})

	private := http.NewServeMux()
	s.routeAuth(private)
	s.routeKeys(private)
	s.routeIssues(private)
	private.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		fail(w, http.StatusNotFound, "there is nothing here")
	})
	// The dashboard's cookie is only good for its own pages.
	mux.Handle("/api/", http.NewCrossOriginProtection().Handler(private))
	mux.Handle("/", s.dashboard())
	return secure(mux)
}

func secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := w.Header()
		header.Set("Content-Security-Policy",
			"default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'; "+
				"base-uri 'none'; form-action 'self'")
		header.Set("Referrer-Policy", "no-referrer")
		header.Set("X-Content-Type-Options", "nosniff")
		header.Set("X-Frame-Options", "DENY")
		header.Set("X-Robots-Tag", "noindex, nofollow")
		next.ServeHTTP(w, r)
	})
}

// dashboard serves the built page, and the page itself for every route inside it.
func (s *Server) dashboard() http.Handler {
	files := http.FileServerFS(s.options.Assets)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			fail(w, http.StatusMethodNotAllowed, "only GET works here")
			return
		}
		path := strings.TrimPrefix(r.URL.Path, "/")
		if strings.HasPrefix(path, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			files.ServeHTTP(w, r)
			return
		}
		if info, err := fs.Stat(s.options.Assets, path); err == nil && !info.IsDir() {
			files.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFileFS(w, r, s.options.Assets, "index.html")
	})
}

// caller is the address a request came from, for rate limits only: it is never kept.
func (s *Server) caller(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if s.options.TrustProxy {
		forwarded := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
		if last := strings.TrimSpace(forwarded[len(forwarded)-1]); last != "" {
			host = last
		}
	}
	// One person usually has an IPv6 /64 whole.
	if address := net.ParseIP(host); address != nil && address.To4() == nil {
		return address.Mask(net.CIDRMask(64, 128)).String() //nolint:mnd // An IPv6 address is 128 bits.
	}
	return host
}

// problem is an error the caller may read.
type problem struct {
	status  int
	message string
}

func (p *problem) Error() string { return p.message }

func refuse(status int, format string, args ...any) error {
	return &problem{status, fmt.Sprintf(format, args...)}
}

// handle runs a handler that returns what to answer.
func (s *Server) handle(next func(w http.ResponseWriter, r *http.Request) (any, error)) http.HandlerFunc {
	return s.handleUpTo(maxAPIBody, next)
}

func (s *Server) handleUpTo(
	limit int64, next func(w http.ResponseWriter, r *http.Request) (any, error),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		answer, err := next(w, r)
		if err != nil {
			s.answerError(w, r, err)
			return
		}
		if _, nothing := answer.(done); nothing {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		respond(w, answer)
	}
}

func (s *Server) answerError(w http.ResponseWriter, r *http.Request, err error) {
	var known *problem
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &known):
		fail(w, known.status, known.message)
	case errors.As(err, &tooLarge):
		fail(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("the request is larger than %d bytes", tooLarge.Limit))
	case errors.Is(err, store.ErrNotFound):
		fail(w, http.StatusNotFound, "not found")
	case errors.Is(err, context.Canceled):
		// Nobody is listening any more.
	default:
		s.log.ErrorContext(r.Context(), "request failed", "method", r.Method, "route", r.Pattern, "error", err)
		fail(w, http.StatusInternalServerError, "something went wrong")
	}
}

// refusal is what every refused request reads.
type refusal struct {
	Error string `json:"error"`
}

func respond(w http.ResponseWriter, answer any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	// The connection may be gone; there is nobody to tell.
	_ = json.NewEncoder(w).Encode(answer)
}

func fail(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(refusal{Error: message})
}

// decode reads a request's JSON body into a value, ignoring unknown fields so
// newer SDKs and clients keep working against older servers.
func decode[T any](r *http.Request) (T, error) {
	var into T
	if err := json.NewDecoder(r.Body).Decode(&into); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			return into, err
		}
		return into, refuse(http.StatusBadRequest, "the body is not the JSON expected here: %v", err)
	}
	return into, nil
}

// done answers a request with nothing.
type done struct{}

// Maintain sweeps what expired and makes the nightly backup, until the context ends.
func (s *Server) Maintain(ctx context.Context) {
	const every = 10 * time.Minute
	const backupHour = 3
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	var backedUp string
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			s.limits.sweep()
			if err := s.store.Sweep(ctx); err != nil {
				s.log.ErrorContext(ctx, "sweep failed", "error", err)
			}
			today := now.UTC().Format(time.DateOnly)
			if now.UTC().Hour() != backupHour || backedUp == today {
				continue
			}
			if _, err := s.store.Backup(ctx); err != nil {
				s.log.ErrorContext(ctx, "backup failed", "error", err)
				continue
			}
			backedUp = today
		}
	}
}

// Backup copies the database next to itself and returns the copy's path.
func (s *Server) Backup(ctx context.Context) (string, error) { return s.store.Backup(ctx) }
