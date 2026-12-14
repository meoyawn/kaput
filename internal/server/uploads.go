package server

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"regexp"

	"github.com/meoyawn/kaput/internal/store"
	"github.com/meoyawn/kaput/internal/symbols"
)

const (
	// maxSymbol is the most a source map may be, as sent and once unpacked, and the most a compressed archive may be.
	maxSymbol = 256 << 20
	// maxSymbolBatch is the most an unpacked symbol archive may be.
	maxSymbolBatch  = 512 << 20
	maxSymbolsBatch = 2000
	maxRevision     = 64
	maxRepository   = 200
	maxRoots        = 20
)

// A build's ID and a symbol's name are parts of a path, and of a file's name in frames.
var plainName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,127}$`)

func (s *Server) routeUploads(mux *http.ServeMux) {
	mux.HandleFunc("PUT /v1/builds/{id}", s.handle(s.saveBuild))
	mux.HandleFunc("POST /v1/symbols", s.handleUpTo(maxSymbol, s.saveSymbols))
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

// openSymbolBody returns the request body, unpacking gzip when declared.
func openSymbolBody(r *http.Request) (io.Reader, func(), error) {
	if r.Header.Get("Content-Encoding") != "gzip" {
		return r.Body, func() {}, nil
	}
	unpacked, err := gzip.NewReader(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) || errors.Is(err, context.Canceled) {
			return nil, nil, err
		}
		return nil, nil, refuse(http.StatusBadRequest, "the body is not gzip: %v", err)
	}
	return unpacked, func() { _ = unpacked.Close() }, nil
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
	body, closeBody, err := openSymbolBody(r)
	if err != nil {
		return nil, err
	}
	defer closeBody()
	content, err := io.ReadAll(io.LimitReader(body, maxSymbol+1))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) || errors.Is(err, context.Canceled) {
			return nil, err
		}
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

// saveSymbols takes a tar archive of source maps as the request's body, packed with gzip or not,
// keeping each under the name of the built file it describes.
func (s *Server) saveSymbols(_ http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.holder(r, store.ScopeUpload()); err != nil {
		return nil, err
	}
	body, closeBody, err := openSymbolBody(r)
	if err != nil {
		return nil, err
	}
	defer closeBody()

	batch := s.store.NewSymbolBatch()
	defer batch.Discard()
	names, err := stageSymbolArchive(body, batch)
	if err != nil {
		return nil, err
	}
	if err := batch.Commit(r.Context()); err != nil {
		return nil, err
	}
	s.resolver.Forget(names...)
	return done{}, nil
}

func stageSymbolArchive(body io.Reader, batch *store.SymbolBatch) ([]string, error) {
	limited := &io.LimitedReader{R: body, N: maxSymbolBatch + 1}
	archive := tar.NewReader(limited)
	seen := map[string]bool{}
	var names []string
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			if limited.N == 0 {
				return nil, refuse(http.StatusRequestEntityTooLarge,
					"the archive is larger than %d bytes", maxSymbolBatch)
			}
			break
		}
		if err != nil {
			return nil, archiveError(err, limited)
		}
		if err := stageArchiveEntry(archive, limited, header, seen, len(names), batch); err != nil {
			return nil, err
		}
		seen[header.Name] = true
		names = append(names, header.Name)
	}
	if len(names) == 0 {
		return nil, refuse(http.StatusBadRequest, "the archive has no source maps")
	}
	return names, nil
}

func stageArchiveEntry(
	archive *tar.Reader, limited *io.LimitedReader, header *tar.Header, seen map[string]bool, count int,
	batch *store.SymbolBatch,
) error {
	if err := checkArchiveEntry(header, seen, count); err != nil {
		return err
	}
	content, err := io.ReadAll(archive)
	if err != nil {
		return archiveError(err, limited)
	}
	if limited.N == 0 {
		return refuse(http.StatusRequestEntityTooLarge, "the archive is larger than %d bytes", maxSymbolBatch)
	}
	if err := symbols.Check(content); err != nil {
		return refuse(http.StatusBadRequest, "source map %q is not valid: %v", header.Name, err)
	}
	return batch.Add(header.Name, store.KindSourceMap, content)
}

func checkArchiveEntry(header *tar.Header, seen map[string]bool, count int) error {
	if count >= maxSymbolsBatch {
		return refuse(http.StatusRequestEntityTooLarge, "an archive may hold at most %d source maps", maxSymbolsBatch)
	}
	if header.Typeflag != tar.TypeReg {
		return refuse(http.StatusBadRequest, "archive entry %q is not a regular file", header.Name)
	}
	if !plainName.MatchString(header.Name) {
		return refuse(http.StatusBadRequest,
			"symbol %q is not a built file's name: letters, digits, dots, - and _", header.Name)
	}
	if seen[header.Name] {
		return refuse(http.StatusBadRequest, "archive has more than one source map for %q", header.Name)
	}
	if header.Size < 0 || header.Size > maxSymbol {
		return refuse(http.StatusRequestEntityTooLarge, "source map %q is larger than %d bytes", header.Name, maxSymbol)
	}
	return nil
}

func archiveError(err error, limited *io.LimitedReader) error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) || errors.Is(err, context.Canceled) {
		return err
	}
	if limited.N == 0 {
		return refuse(http.StatusRequestEntityTooLarge, "the archive is larger than %d bytes", maxSymbolBatch)
	}
	return refuse(http.StatusBadRequest, "the body is not a valid tar archive: %v", err)
}
