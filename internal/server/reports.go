package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/meoyawn/kaput/internal/stack"
	"github.com/meoyawn/kaput/internal/store"
)

const (
	maxReportBody = 256 << 10
	maxErrors     = 20
	maxSource     = 40
	maxVersion    = 40
	maxBuild      = 64
	maxSystem     = 60
	maxType       = 100
	maxMessage    = 500
	maxPlace      = 200
	maxStack      = 16000
	maxContext    = 16000
	maxCount      = 100000
	defaultSource = "app"
)

func (s *Server) routeReports(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/reports", anyPage(s.handleUpTo(maxReportBody, s.takeReport)))
	mux.HandleFunc("OPTIONS /v1/reports", anyPage(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Access-Control-Allow-Methods", "POST")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		w.Header().Set("Access-Control-Max-Age", "86400")
		w.WriteHeader(http.StatusNoContent)
	}))
}

// anyPage lets a page on any origin send and read the answer: a report carries no credentials.
func anyPage(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		next(w, r)
	}
}

// reportBody is api/openapi.yaml's Report.
type reportBody struct {
	Source   string      `json:"source"`
	Platform string      `json:"platform"`
	Version  string      `json:"version"`
	Build    string      `json:"build"`
	System   string      `json:"system"`
	Errors   []errorBody `json:"errors"`
}

// errorBody is api/openapi.yaml's Error.
type errorBody struct {
	Kind    string `json:"kind"`
	Type    string `json:"type"`
	Message string `json:"message"`
	Place   string `json:"place"`
	Stack   string `json:"stack"`
	// Handled is false for an error nothing caught; absent, it was caught.
	Handled *bool           `json:"handled"`
	Count   int             `json:"count"`
	Context json.RawMessage `json:"context"`
}

func (s *Server) takeReport(_ http.ResponseWriter, r *http.Request) (any, error) {
	body, err := decode[reportBody](r)
	if err != nil {
		return nil, err
	}
	platform, err := checkReport(&body)
	if err != nil {
		return nil, err
	}
	if !s.limits.allow("reports "+s.caller(r), reportsPerSecond, reportsBurst) ||
		!s.limits.allow("reports", reportsTotalPerSecond, reportsTotalBurst) {
		return nil, refuse(http.StatusTooManyRequests, "too many reports, what was sent is dropped")
	}
	if platform == store.PlatformWeb() && body.System == "" {
		body.System = browserOf(r.UserAgent())
	}
	for i := range body.Errors {
		if err := s.file(r, &body, platform, &body.Errors[i]); err != nil {
			return nil, err
		}
	}
	return done{}, nil
}

func checkReport(body *reportBody) (store.Platform, error) {
	platform, err := store.NewPlatformFromValue(body.Platform)
	if err != nil {
		return platform, refuse(http.StatusBadRequest, "%v", err)
	}
	if body.Source == "" {
		body.Source = defaultSource
	}
	body.Source = truncateUTF8(body.Source, maxSource)
	body.Version = truncateUTF8(body.Version, maxVersion)
	body.Build = truncateUTF8(body.Build, maxBuild)
	body.System = truncateUTF8(body.System, maxSystem)
	if len(body.Errors) == 0 {
		return platform, refuse(http.StatusBadRequest, "errors must hold at least 1 error")
	}
	if len(body.Errors) > maxErrors {
		body.Errors = body.Errors[:maxErrors]
	}
	for i := range body.Errors {
		if err := normalizeError(i, &body.Errors[i]); err != nil {
			return platform, err
		}
	}
	return platform, nil
}

func normalizeError(index int, body *errorBody) error {
	if body.Type == "" {
		return refuse(http.StatusBadRequest, "errors[%d].type is empty", index)
	}
	body.Type = truncateUTF8(body.Type, maxType)
	body.Message = truncateUTF8(body.Message, maxMessage)
	body.Place = truncateUTF8(body.Place, maxPlace)
	body.Stack = truncateUTF8(body.Stack, maxStack)
	body.Count = min(max(body.Count, 1), maxCount)
	if kind, err := store.NewKindFromValue(body.Kind); err == nil {
		body.Kind = kind.String()
	} else {
		body.Kind = store.KindError().String()
	}
	body.Context = normalizeContext(body.Context)
	return nil
}

func normalizeContext(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, trimmed); err != nil {
		return nil
	}
	if compact.Len() > maxContext || compact.String() == "{}" {
		return nil
	}
	return compact.Bytes()
}

// truncateUTF8 shortens text to at most limit bytes without splitting a UTF-8 rune.
func truncateUTF8(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut]
}

// file reads one error's stack, makes it readable and puts it in its issue.
func (s *Server) file(r *http.Request, body *reportBody, platform store.Platform, each *errorBody) error {
	// Checked before anything was kept.
	kind, _ := store.NewKindFromValue(each.Kind)
	frames := stack.Parse(each.Stack)
	errorType, err := s.resolver.Resolve(each.Type, frames)
	if err != nil {
		// The report is worth keeping unreadable.
		s.log.WarnContext(r.Context(), "symbols failed", "error", err)
	}
	// The frames under a root of the build are the program's own, wherever its build machine kept them.
	var roots map[string]string
	if build, err := s.store.Build(r.Context(), body.Build); err == nil && build != nil {
		roots = build.Roots
	}
	stack.Classify(frames, roots)
	fault := store.Fault{
		Fingerprint: stack.Fingerprint(kind.String(), errorType, each.Place, each.Message, frames),
		Kind:        kind, Type: errorType,
	}
	if top := stack.Top(frames); top != nil {
		fault.Top = describe(top)
	}
	_, err = s.store.Record(r.Context(), fault, &store.Report{
		Source: body.Source, Platform: platform, Version: body.Version, Build: body.Build, System: body.System,
		Handled: each.Handled == nil || *each.Handled, Message: each.Message, Place: each.Place, Stack: each.Stack,
		Frames: frames, Count: max(each.Count, 1), Context: each.Context,
	})
	return err
}

func describe(frame *stack.Frame) string {
	where := frame.File
	if frame.Line > 0 {
		where = fmt.Sprintf("%s:%d", frame.File, frame.Line)
	}
	if frame.Function == "" {
		return where
	}
	return frame.Function + " (" + where + ")"
}

// browserOf names a browser and its system from its user agent, which is not kept. The newcomers go first: every
// browser also claims to be the older ones.
func browserOf(userAgent string) string {
	browser := firstOf(userAgent, [][2]string{
		{"Edg", "Edge"},
		{"OPR/", "Opera"},
		{"SamsungBrowser", "Samsung Internet"},
		{"FxiOS", "Firefox"},
		{"Firefox", "Firefox"},
		{"CriOS", "Chrome"},
		{"Chrome", "Chrome"},
		{"Safari", "Safari"},
	})
	system := firstOf(userAgent, [][2]string{
		{"iPhone", "iOS"},
		{"iPad", "iOS"},
		{"Android", "Android"},
		{"CrOS", "ChromeOS"},
		{"Windows", "Windows"},
		{"Macintosh", "macOS"},
		{"Linux", "Linux"},
	})
	if browser == "" || system == "" {
		return browser + system
	}
	return browser + " on " + system
}

func firstOf(text string, names [][2]string) string {
	for _, each := range names {
		if strings.Contains(text, each[0]) {
			return each[1]
		}
	}
	return ""
}
