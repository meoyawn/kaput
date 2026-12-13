package server

import (
	"compress/gzip"
	"io"
	"net/http"
	"regexp"

	"github.com/meoyawn/kaput/internal/store"
	"github.com/meoyawn/kaput/internal/symbols"
)

const (
	// maxSymbol is the most a source map may be, as sent and once unpacked.
	maxSymbol     = 256 << 20
	maxRevision   = 64
	maxRepository = 200
	maxRoots      = 20
)

// A build's ID and a symbol's name are parts of a path, and of a file's name in frames.
var plainName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,127}$`)

func (s *Server) routeUploads(mux *http.ServeMux) {
	mux.HandleFunc("PUT /v1/builds/{id}", s.handle(s.saveBuild))
	mux.HandleFunc("PUT /v1/symbols/{name}", s.handleUpTo(maxSymbol, s.saveSymbol))
}

// buildBody is api/openapi.yaml's Build.
type buildBody struct {
	Source     string            `json:"source"`
	Platform   string            `json:"platform"`
	Version    string            `json:"version"`
	Patch      int               `json:"patch"`
	Revision   string            `json:"revision"`
	Repository string            `json:"repository"`
	Roots      map[string]string `json:"roots"`
}

func (s *Server) saveBuild(_ http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.holder(r, store.ScopeUpload()); err != nil {
		return nil, err
	}
	id := r.PathValue("id")
	if !plainName.MatchString(id) || len(id) > maxBuild {
		return nil, refuse(http.StatusBadRequest, "a build's ID is up to %d letters, digits, dots, - and _", maxBuild)
	}
	body, err := decode[buildBody](r)
	if err != nil {
		return nil, err
	}
	platform, err := checkBuild(&body)
	if err != nil {
		return nil, err
	}
	return done{}, s.store.SaveBuild(r.Context(), &store.Build{
		ID: id, Source: body.Source, Platform: platform.String(), Version: body.Version, Patch: body.Patch,
		Revision: body.Revision, Repository: body.Repository, Roots: body.Roots,
	})
}

func checkBuild(body *buildBody) (store.Platform, error) {
	platform, err := store.NewPlatformFromValue(body.Platform)
	if err != nil {
		return platform, refuse(http.StatusBadRequest, "%v", err)
	}
	if body.Source == "" {
		body.Source = defaultSource
	}
	body.Source = truncateUTF8(body.Source, maxSource)
	body.Version = truncateUTF8(body.Version, maxVersion)
	body.Revision = truncateUTF8(body.Revision, maxRevision)
	body.Repository = truncateUTF8(body.Repository, maxRepository)
	if body.Patch < 0 {
		body.Patch = 0
	}
	if len(body.Roots) > maxRoots {
		return platform, refuse(http.StatusBadRequest, "a field of the build is too long")
	}
	if body.Roots == nil {
		body.Roots = map[string]string{}
	}
	return platform, nil
}

// saveSymbol takes a source map as the request's body, packed with gzip or not, under the name of the file it
// describes.
func (s *Server) saveSymbol(_ http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.holder(r, store.ScopeUpload()); err != nil {
		return nil, err
	}
	name := r.PathValue("name")
	if !plainName.MatchString(name) {
		return nil, refuse(http.StatusBadRequest, "a symbol's name is the built file's: letters, digits, dots, - and _")
	}
	var body io.Reader = r.Body
	if r.Header.Get("Content-Encoding") == "gzip" {
		unpacked, err := gzip.NewReader(r.Body)
		if err != nil {
			return nil, refuse(http.StatusBadRequest, "the body is not gzip: %v", err)
		}
		defer unpacked.Close()
		body = unpacked
	}
	content, err := io.ReadAll(io.LimitReader(body, maxSymbol+1))
	if err != nil {
		return nil, refuse(http.StatusBadRequest, "the body ended early: %v", err)
	}
	if len(content) > maxSymbol {
		return nil, refuse(http.StatusRequestEntityTooLarge, "the source map is larger than %d bytes", maxSymbol)
	}
	if err := symbols.Check(content); err != nil {
		return nil, refuse(http.StatusBadRequest, "this is not a source map: %v", err)
	}
	if err := s.store.SaveSymbol(r.Context(), name, store.KindSourceMap, content); err != nil {
		return nil, err
	}
	s.resolver.Forget(name)
	return done{}, nil
}
