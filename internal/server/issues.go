package server

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/meoyawn/kaput/internal/store"
)

func (s *Server) routeIssues(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/issues", s.handle(s.listIssues))
	mux.HandleFunc("GET /api/issues/{id}", s.handle(s.readIssue))
	mux.HandleFunc("POST /api/issues/{id}/state", s.handle(s.moveIssue))
	mux.HandleFunc("GET /api/builds", s.handle(s.listBuilds))
	mux.HandleFunc("GET /api/symbols", s.handle(s.listSymbols))
	mux.HandleFunc("POST /api/query", s.handle(s.query))
}

// query answers a person's SQL from a connection that cannot write.
func (s *Server) query(_ http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.holder(r, store.ScopeIssues()); err != nil {
		return nil, err
	}
	body, err := decode[struct {
		SQL string `json:"sql"`
	}](r)
	if err != nil {
		return nil, err
	}
	table, err := s.store.Query(r.Context(), body.SQL)
	if said, ok := errors.AsType[*store.QueryError](err); ok {
		return nil, refuse(http.StatusBadRequest, "%v", said)
	}
	return table, err
}

func (s *Server) listIssues(_ http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.holder(r, store.ScopeIssues()); err != nil {
		return nil, err
	}
	query := r.URL.Query()
	filter := store.Filter{
		State: query.Get("state"), Platform: query.Get("platform"), Source: query.Get("source"),
		Search: query.Get("q"),
	}
	if filter.State != "" {
		if _, err := store.NewStateFromValue(filter.State); err != nil {
			return nil, refuse(http.StatusBadRequest, "%v", err)
		}
	}
	return s.store.Issues(r.Context(), filter)
}

func issueID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return 0, refuse(http.StatusNotFound, "there is no issue %q", cut(r.PathValue("id"), maxName))
	}
	return id, nil
}

func cut(text string, most int) string {
	if len(text) <= most {
		return text
	}
	return text[:most]
}

func (s *Server) readIssue(_ http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.holder(r, store.ScopeIssues()); err != nil {
		return nil, err
	}
	id, err := issueID(r)
	if err != nil {
		return nil, err
	}
	return s.store.Issue(r.Context(), id)
}

func (s *Server) moveIssue(_ http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.holder(r, store.ScopeIssues()); err != nil {
		return nil, err
	}
	id, err := issueID(r)
	if err != nil {
		return nil, err
	}
	body, err := decode[struct {
		State   string `json:"state"`
		FixedIn string `json:"fixedIn"`
	}](r)
	if err != nil {
		return nil, err
	}
	if len(body.FixedIn) > maxVersion {
		return nil, refuse(http.StatusBadRequest, "fixedIn is longer than %d bytes", maxVersion)
	}
	state, err := store.NewStateFromValue(body.State)
	if err != nil {
		return nil, refuse(http.StatusBadRequest, "%v", err)
	}
	return done{}, s.store.SetState(r.Context(), id, state, body.FixedIn)
}

func (s *Server) listBuilds(_ http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.holder(r, store.ScopeIssues()); err != nil {
		return nil, err
	}
	return s.store.Builds(r.Context())
}

func (s *Server) listSymbols(_ http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.holder(r, store.ScopeIssues()); err != nil {
		return nil, err
	}
	return s.store.Symbols(r.Context())
}
