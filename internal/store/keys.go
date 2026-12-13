package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

const (
	loginLife = 10 * time.Minute
	day       = 24 * time.Hour
	codeBytes = 3
)

// Scope is what a key may do.
type Scope struct{ value string }

const (
	scopeIssues = "issues"
	scopeUpload = "upload"
)

// ScopeIssues reads issues and sorts them: a person's command line.
func ScopeIssues() Scope { return Scope{scopeIssues} }

// ScopeUpload only adds builds and symbols: a release's CI.
func ScopeUpload() Scope { return Scope{scopeUpload} }

func (s Scope) String() string { return s.value }

// NewScopeFromValue parses a scope.
func NewScopeFromValue(value string) (Scope, error) {
	switch value {
	case scopeIssues, scopeUpload:
		return Scope{value}, nil
	default:
		return Scope{}, fmt.Errorf("scope %q is neither %s nor %s", value, scopeIssues, scopeUpload)
	}
}

// NewOwnerKey makes the key that signs in to the dashboard, replacing the one before and signing every browser out.
func (s *Store) NewOwnerKey(ctx context.Context) (string, error) {
	key := newSecret("kaput_owner_")
	err := s.transact(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM sessions"); err != nil {
			return fmt.Errorf("sign browsers out: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO owner VALUES (1, ?, ?)
			ON CONFLICT (only) DO UPDATE SET digest = excluded.digest, created = excluded.created`,
			digest(key), s.now().Unix()); err != nil {
			return fmt.Errorf("save owner key: %w", err)
		}
		return nil
	})
	return key, err
}

// IsOwnerKey says whether a key is the owner's.
func (s *Store) IsOwnerKey(ctx context.Context, key string) (bool, error) {
	var found bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM owner WHERE digest IS ?)", digest(key)).Scan(&found)
	if err != nil {
		return false, fmt.Errorf("look for owner key: %w", err)
	}
	return found, nil
}

// APIKey is a key a program holds, without its secret.
type APIKey struct {
	ID      int64
	Name    string
	Scope   Scope
	Created time.Time
	// Used is the day it last worked, zero before the first.
	Used time.Time
}

// NewAPIKey makes a key and returns its secret, which is not kept.
func (s *Store) NewAPIKey(ctx context.Context, name string, scope Scope) (*APIKey, string, error) {
	secret, now := newSecret("kaput_"+scope.value+"_"), s.now()
	result, err := s.db.ExecContext(ctx, "INSERT INTO keys (name, scope, digest, created) VALUES (?, ?, ?, ?)",
		name, scope.value, digest(secret), now.Unix())
	if err != nil {
		return nil, "", fmt.Errorf("save key %q: %w", name, err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return nil, "", fmt.Errorf("read key %q's ID: %w", name, err)
	}
	return &APIKey{ID: id, Name: name, Scope: scope, Created: now}, secret, nil
}

// APIKeys lists every key, newest first.
func (s *Store) APIKeys(ctx context.Context) ([]APIKey, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id, name, scope, created, used FROM keys ORDER BY id DESC")
	if err != nil {
		return nil, fmt.Errorf("list keys: %w", err)
	}
	defer rows.Close()
	all := []APIKey{}
	for rows.Next() {
		var each APIKey
		var created, used int64
		if err := rows.Scan(&each.ID, &each.Name, &each.Scope.value, &created, &used); err != nil {
			return nil, fmt.Errorf("read key: %w", err)
		}
		each.Created = time.Unix(created, 0).UTC()
		if used > 0 {
			each.Used = time.Unix(used, 0).UTC()
		}
		all = append(all, each)
	}
	return all, rows.Err()
}

// KeyScope is what a secret may do, [ErrNotFound] when it is no key. It notes the day the key worked.
func (s *Store) KeyScope(ctx context.Context, secret string) (Scope, error) {
	var scope Scope
	var id, used int64
	err := s.db.QueryRowContext(ctx, "SELECT id, scope, used FROM keys WHERE digest IS ?", digest(secret)).
		Scan(&id, &scope.value, &used)
	if err != nil {
		return Scope{}, missing(err)
	}
	if today := s.now().Truncate(day).Unix(); used != today {
		if _, err := s.db.ExecContext(ctx, "UPDATE keys SET used = ? WHERE id IS ?", today, id); err != nil {
			return Scope{}, fmt.Errorf("note key %d's use: %w", id, err)
		}
	}
	return scope, nil
}

// DeleteAPIKey revokes a key.
func (s *Store) DeleteAPIKey(ctx context.Context, id int64) error {
	result, err := s.db.ExecContext(ctx, "DELETE FROM keys WHERE id IS ?", id)
	return expectDeleted(result, err)
}

// DeleteOwnAPIKey revokes the key a secret is: a command line signing itself out.
func (s *Store) DeleteOwnAPIKey(ctx context.Context, secret string) error {
	result, err := s.db.ExecContext(ctx, "DELETE FROM keys WHERE digest IS ?", digest(secret))
	return expectDeleted(result, err)
}

func expectDeleted(result sql.Result, err error) error {
	if err != nil {
		return fmt.Errorf("delete: %w", err)
	}
	if deleted, err := result.RowsAffected(); err != nil || deleted == 0 {
		return errors.Join(err, ErrNotFound)
	}
	return nil
}

// Login is a command line asking to be let in.
type Login struct {
	ID string
	// Secret is what the command line keeps: its key once the owner approves.
	Secret string
	// Code is what both the command line and the page show.
	Code string
	Name string
}

// NewLogin starts a command line's sign-in.
func (s *Store) NewLogin(ctx context.Context, name string) (*Login, error) {
	login := &Login{
		ID: newSecret("")[:22], Secret: newSecret("kaput_" + scopeIssues + "_"), Name: name,
		Code: fmt.Sprintf("%X", []byte(newSecret(""))[:codeBytes]),
	}
	if _, err := s.db.ExecContext(ctx, "INSERT INTO logins VALUES (?, ?, ?, ?, ?)",
		login.ID, digest(login.Secret), login.Code, name, s.now().Add(loginLife).Unix()); err != nil {
		return nil, fmt.Errorf("save login: %w", err)
	}
	return login, nil
}

// PendingLogin is a sign-in the owner has not answered, without its secret.
func (s *Store) PendingLogin(ctx context.Context, id string) (*Login, error) {
	login := &Login{ID: id}
	err := s.db.QueryRowContext(ctx, "SELECT code, name FROM logins WHERE id IS ? AND expires > ?",
		id, s.now().Unix()).Scan(&login.Code, &login.Name)
	return login, missing(err)
}

// ApproveLogin turns a pending sign-in into a key.
func (s *Store) ApproveLogin(ctx context.Context, id string) error {
	return s.transact(ctx, func(tx *sql.Tx) error {
		var name, secretDigest string
		err := tx.QueryRowContext(ctx, "DELETE FROM logins WHERE id IS ? AND expires > ? RETURNING name, digest",
			id, s.now().Unix()).Scan(&name, &secretDigest)
		if err != nil {
			return missing(err)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO keys (name, scope, digest, created) VALUES (?, ?, ?, ?)",
			name, scopeIssues, secretDigest, s.now().Unix()); err != nil {
			return fmt.Errorf("save key %q: %w", name, err)
		}
		return nil
	})
}

// RefuseLogin drops a pending sign-in.
func (s *Store) RefuseLogin(ctx context.Context, id string) error {
	result, err := s.db.ExecContext(ctx, "DELETE FROM logins WHERE id IS ?", id)
	return expectDeleted(result, err)
}

// LoginWaits says whether a command line's sign-in is still unanswered.
func (s *Store) LoginWaits(ctx context.Context, secret string) (bool, error) {
	var waits bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM logins WHERE digest IS ? AND expires > ?)",
		digest(secret), s.now().Unix()).Scan(&waits)
	if err != nil {
		return false, fmt.Errorf("look for login: %w", err)
	}
	return waits, nil
}

// Sweep deletes what has expired.
func (s *Store) Sweep(ctx context.Context) error {
	now := s.now().Unix()
	if _, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE expires < ?", now); err != nil {
		return fmt.Errorf("sweep: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, "DELETE FROM logins WHERE expires < ?", now); err != nil {
		return fmt.Errorf("sweep: %w", err)
	}
	return nil
}
