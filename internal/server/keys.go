package server

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/meoyawn/crashjar/internal/store"
)

func (s *Server) routeKeys(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/keys", s.handle(s.listKeys))
	mux.HandleFunc("POST /api/keys", s.handle(s.newKey))
	mux.HandleFunc("DELETE /api/keys/mine", s.handle(s.dropOwnKey))
	mux.HandleFunc("DELETE /api/keys/{id}", s.handle(s.dropKey))
}

type keyAnswer struct {
	ID      int64       `json:"id"`
	Name    string      `json:"name"`
	Scope   store.Scope `json:"scope"`
	Created time.Time   `json:"created"`
	// Used is the day it last worked, null before the first.
	Used *time.Time `json:"used"`
	// Secret is shown once, when the key is made.
	Secret string `json:"secret,omitempty"`
}

func newKeyAnswer(key *store.APIKey, secret string) keyAnswer {
	answer := keyAnswer{ID: key.ID, Name: key.Name, Scope: key.Scope, Created: key.Created, Secret: secret}
	if !key.Used.IsZero() {
		answer.Used = &key.Used
	}
	return answer
}

func (s *Server) listKeys(_ http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.owner(r); err != nil {
		return nil, err
	}
	keys, err := s.store.APIKeys(r.Context())
	if err != nil {
		return nil, err
	}
	answers := []keyAnswer{}
	for i := range keys {
		answers = append(answers, newKeyAnswer(&keys[i], ""))
	}
	return answers, nil
}

func (s *Server) newKey(_ http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.owner(r); err != nil {
		return nil, err
	}
	body, err := decode[struct {
		Name  string `json:"name"`
		Scope string `json:"scope"`
	}](r)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(body.Name)
	if name == "" || len(name) > maxName {
		return nil, refuse(http.StatusBadRequest, "name must be 1 to %d characters", maxName)
	}
	scope, err := store.NewScopeFromValue(body.Scope)
	if err != nil {
		return nil, refuse(http.StatusBadRequest, "%v", err)
	}
	key, secret, err := s.store.NewAPIKey(r.Context(), name, scope)
	if err != nil {
		return nil, err
	}
	return newKeyAnswer(key, secret), nil
}

func (s *Server) dropKey(_ http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.owner(r); err != nil {
		return nil, err
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return nil, refuse(http.StatusNotFound, "not found")
	}
	return done{}, s.store.DeleteAPIKey(r.Context(), id)
}

// dropOwnKey is a command line signing itself out.
func (s *Server) dropOwnKey(_ http.ResponseWriter, r *http.Request) (any, error) {
	return done{}, s.store.DeleteOwnAPIKey(r.Context(), bearer(r))
}
