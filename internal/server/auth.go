package server

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/meoyawn/kaput/internal/store"
)

const maxName = 60

func (s *Server) routeAuth(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/session", s.handle(s.session))
	mux.HandleFunc("POST /api/sign-in", s.handle(s.signIn))
	mux.HandleFunc("POST /api/sign-out", s.handle(s.signOut))
	mux.HandleFunc("POST /api/logins", s.handle(s.startLogin))
	mux.HandleFunc("GET /api/logins/mine", s.handle(s.myLogin))
	mux.HandleFunc("GET /api/logins/{id}", s.handle(s.readLogin))
	mux.HandleFunc("POST /api/logins/{id}/approve", s.handle(s.approveLogin))
	mux.HandleFunc("DELETE /api/logins/{id}", s.handle(s.refuseLogin))
}

// cookieName is bound to the host when the dashboard is served over HTTPS.
func (s *Server) cookieName() string {
	if s.options.Base.Scheme == "https" {
		return "__Host-kaput"
	}
	return "kaput"
}

func (s *Server) setCookie(w http.ResponseWriter, token string, maxAge int) {
	//nolint:gosec // A cookie is secure whenever the dashboard is; only a development one is served over HTTP.
	http.SetCookie(w, &http.Cookie{
		Name: s.cookieName(), Value: token, Path: "/", MaxAge: maxAge, HttpOnly: true,
		Secure: s.options.Base.Scheme == "https", SameSite: http.SameSiteLaxMode,
	})
}

// bearer is the key a program sent.
func bearer(r *http.Request) string {
	key, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return key
}

// owner lets only a browser signed in with the owner key through.
func (s *Server) owner(r *http.Request) error {
	cookie, err := r.Cookie(s.cookieName())
	if err != nil {
		return refuse(http.StatusUnauthorized, "sign in first")
	}
	signedIn, err := s.store.IsSession(r.Context(), cookie.Value)
	if err != nil {
		return err
	}
	if !signedIn {
		return refuse(http.StatusUnauthorized, "sign in first")
	}
	return nil
}

// holder lets the owner's browser through, and a program whose key has the scope.
func (s *Server) holder(r *http.Request, needed store.Scope) error {
	key := bearer(r)
	if key == "" {
		return s.owner(r)
	}
	caller := "key " + s.caller(r)
	if s.limits.blocked(caller) {
		return refuse(http.StatusTooManyRequests, "too many requests, wait a little")
	}
	scope, err := s.store.KeyScope(r.Context(), key)
	if errors.Is(err, store.ErrNotFound) {
		s.limits.allow(caller, guessPerSecond, guessBurst)
		return refuse(http.StatusUnauthorized, "this key is not one of this server's, or was revoked")
	}
	if err != nil {
		return err
	}
	if scope != needed {
		return refuse(http.StatusForbidden, "this needs a key with the %s scope, and this one has %s", needed, scope)
	}
	return nil
}

type sessionAnswer struct {
	SignedIn bool `json:"signedIn"`
}

func (s *Server) session(_ http.ResponseWriter, r *http.Request) (any, error) {
	err := s.owner(r)
	if _, refused := errors.AsType[*problem](err); refused {
		return sessionAnswer{}, nil
	}
	return sessionAnswer{SignedIn: err == nil}, err
}

func (s *Server) signIn(w http.ResponseWriter, r *http.Request) (any, error) {
	body, err := decode[struct {
		Key string `json:"key"`
	}](r)
	if err != nil {
		return nil, err
	}
	if !s.limits.allow("sign-in "+s.caller(r), guessPerSecond, guessBurst) {
		return nil, refuse(http.StatusTooManyRequests, "too many tries, wait a little")
	}
	isOwner, err := s.store.IsOwnerKey(r.Context(), strings.TrimSpace(body.Key))
	if err != nil {
		return nil, err
	}
	if !isOwner {
		return nil, refuse(http.StatusUnauthorized, "that is not the owner key")
	}
	token, expires, err := s.store.NewSession(r.Context())
	if err != nil {
		return nil, err
	}
	s.setCookie(w, token, int(time.Until(expires).Seconds()))
	return sessionAnswer{SignedIn: true}, nil
}

func (s *Server) signOut(w http.ResponseWriter, r *http.Request) (any, error) {
	if cookie, err := r.Cookie(s.cookieName()); err == nil {
		if err := s.store.EndSession(r.Context(), cookie.Value); err != nil {
			return nil, err
		}
	}
	s.setCookie(w, "", -1)
	return done{}, nil
}

type loginAnswer struct {
	// Secret is only in the answer to the command line that asked.
	Secret string `json:"secret,omitempty"`
	Code   string `json:"code"`
	Name   string `json:"name"`
	// Link is the page where the owner answers.
	Link string `json:"link,omitempty"`
}

// startLogin is a command line asking to be let in: anyone may ask, and only the owner's browser can say yes.
func (s *Server) startLogin(_ http.ResponseWriter, r *http.Request) (any, error) {
	body, err := decode[struct {
		Name string `json:"name"`
	}](r)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(body.Name)
	if name == "" || len(name) > maxName {
		return nil, refuse(http.StatusBadRequest, "name must be 1 to %d characters", maxName)
	}
	if !s.limits.allow("login "+s.caller(r), guessPerSecond, guessBurst) {
		return nil, refuse(http.StatusTooManyRequests, "too many tries, wait a little")
	}
	login, err := s.store.NewLogin(r.Context(), name)
	if err != nil {
		return nil, err
	}
	return loginAnswer{
		Secret: login.Secret, Code: login.Code, Name: login.Name,
		Link: s.options.Base.JoinPath("login", login.ID).String(),
	}, nil
}

type loginState struct {
	// State is waiting, approved or gone.
	State string `json:"state"`
}

// myLogin tells a command line how its asking went, by the secret it holds.
func (s *Server) myLogin(_ http.ResponseWriter, r *http.Request) (any, error) {
	secret := bearer(r)
	if _, err := s.store.KeyScope(r.Context(), secret); err == nil {
		return loginState{"approved"}, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	waits, err := s.store.LoginWaits(r.Context(), secret)
	if err != nil {
		return nil, err
	}
	if waits {
		return loginState{"waiting"}, nil
	}
	return loginState{"gone"}, nil
}

func (s *Server) readLogin(_ http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.owner(r); err != nil {
		return nil, err
	}
	login, err := s.store.PendingLogin(r.Context(), r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	return loginAnswer{Code: login.Code, Name: login.Name}, nil
}

func (s *Server) approveLogin(_ http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.owner(r); err != nil {
		return nil, err
	}
	return done{}, s.store.ApproveLogin(r.Context(), r.PathValue("id"))
}

func (s *Server) refuseLogin(_ http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.owner(r); err != nil {
		return nil, err
	}
	return done{}, s.store.RefuseLogin(r.Context(), r.PathValue("id"))
}
