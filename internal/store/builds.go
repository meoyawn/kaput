package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// Build is what a release's CI said of a build.
type Build struct {
	ID       string `json:"id"`
	Source   string `json:"source"`
	Platform string `json:"platform"`
	Version  string `json:"version"`
	// Patch is the number of a patch over the release, 0 for the release itself.
	Patch int `json:"patch"`
	// Revision is the commit it was built from.
	Revision string `json:"revision"`
	// Repository is where a person reads that commit, such as https://github.com/acme/app.
	Repository string `json:"repository"`
	// Roots turn the start of a frame's file into a folder of the repository.
	Roots   map[string]string `json:"roots"`
	Created time.Time         `json:"created"`
}

// SaveBuild keeps what CI said of a build, replacing what it said before.
func (s *Store) SaveBuild(ctx context.Context, build *Build) error {
	roots, err := json.Marshal(build.Roots)
	if err != nil {
		return fmt.Errorf("write roots of build %q: %w", build.ID, err)
	}
	source := build.Source
	if source == "" {
		source = "app"
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO builds (id, source, platform, version, patch, revision, repository, roots, created)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET source = excluded.source, platform = excluded.platform,
			version = excluded.version, patch = excluded.patch, revision = excluded.revision,
			repository = excluded.repository, roots = excluded.roots`,
		build.ID, source, build.Platform, build.Version, build.Patch, build.Revision, build.Repository,
		string(roots), s.now().Unix()); err != nil {
		return fmt.Errorf("save build %q: %w", build.ID, err)
	}
	return nil
}

const buildColumns = "id, source, platform, version, patch, revision, repository, roots, created"

func scanBuild(row interface{ Scan(dest ...any) error }) (*Build, error) {
	var build Build
	var roots string
	var created int64
	if err := row.Scan(&build.ID, &build.Source, &build.Platform, &build.Version, &build.Patch, &build.Revision,
		&build.Repository, &roots, &created); err != nil {
		return nil, missing(err)
	}
	build.Created = time.Unix(created, 0).UTC()
	if err := json.Unmarshal([]byte(roots), &build.Roots); err != nil {
		return nil, fmt.Errorf("read roots of build %q: %w", build.ID, err)
	}
	return &build, nil
}

// Build reads one build.
func (s *Store) Build(ctx context.Context, id string) (*Build, error) {
	return scanBuild(s.db.QueryRowContext(ctx, "SELECT "+buildColumns+" FROM builds WHERE id IS ?", id))
}

// Builds lists the latest builds, newest first.
func (s *Store) Builds(ctx context.Context) ([]Build, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+buildColumns+" FROM builds ORDER BY created DESC, id LIMIT 200")
	if err != nil {
		return nil, fmt.Errorf("list builds: %w", err)
	}
	defer rows.Close()
	all := []Build{}
	for rows.Next() {
		build, err := scanBuild(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, *build)
	}
	return all, rows.Err()
}

// Symbol is an uploaded file that makes stacks readable.
type Symbol struct {
	// Name is what frames call the file it describes.
	Name    string    `json:"name"`
	Kind    string    `json:"kind"`
	Size    int64     `json:"size"`
	Created time.Time `json:"created"`
}

// KindSourceMap is a source map, of JavaScript or of WebAssembly.
const KindSourceMap = "sourcemap"

type stagedSymbol struct {
	name     string
	kind     string
	digest   string
	size     int64
	tempPath string
}

// SymbolBatch stages symbol files on disk as they arrive and commits them all in one transaction.
type SymbolBatch struct {
	store     *Store
	items     []stagedSymbol
	committed bool
}

// NewSymbolBatch starts staging a batch of symbols. Defer Discard so temporary files are removed on error.
func (s *Store) NewSymbolBatch() *SymbolBatch { return &SymbolBatch{store: s} }

// Add stages one symbol's bytes in a temporary file for later commit.
func (b *SymbolBatch) Add(name, kind string, content []byte) error {
	sumText, tempPath, err := b.store.writeTempSymbol(name, content)
	if err != nil {
		return err
	}
	b.items = append(b.items, stagedSymbol{
		name: name, kind: kind, digest: sumText, size: int64(len(content)), tempPath: tempPath,
	})
	return nil
}

// Discard removes any staged temporary files that were not committed.
func (b *SymbolBatch) Discard() {
	if b.committed {
		return
	}
	for i := range b.items {
		if b.items[i].tempPath != "" {
			_ = os.Remove(b.items[i].tempPath)
			b.items[i].tempPath = ""
		}
	}
}

// Commit records every staged symbol in one SQLite transaction and moves its file into place.
func (b *SymbolBatch) Commit(ctx context.Context) error {
	if len(b.items) == 0 {
		b.committed = true
		return nil
	}
	var replaced []string
	now := b.store.now().Unix()
	err := b.store.transact(ctx, func(tx *sql.Tx) error {
		var err error
		replaced, err = b.upsertRows(ctx, tx, now)
		if err != nil {
			return err
		}
		return b.publishFiles()
	})
	if err != nil {
		return err
	}
	b.committed = true
	for _, old := range replaced {
		if err := b.store.dropUnused(ctx, old); err != nil {
			return err
		}
	}
	return nil
}

func (b *SymbolBatch) upsertRows(ctx context.Context, tx *sql.Tx, now int64) ([]string, error) {
	seen := map[string]bool{}
	var replaced []string
	for i := range b.items {
		item := &b.items[i]
		var before string
		err := tx.QueryRowContext(ctx, "SELECT digest FROM symbols WHERE name IS ?", item.name).Scan(&before)
		if err != nil && !errors.Is(missing(err), ErrNotFound) {
			return nil, fmt.Errorf("look for symbol %q: %w", item.name, err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO symbols VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (name) DO UPDATE SET kind = excluded.kind, digest = excluded.digest, size = excluded.size,
				created = excluded.created`,
			item.name, item.kind, item.digest, item.size, now); err != nil {
			return nil, fmt.Errorf("save symbol %q: %w", item.name, err)
		}
		if before != "" && before != item.digest && !seen[before] {
			seen[before] = true
			replaced = append(replaced, before)
		}
	}
	return replaced, nil
}

func (b *SymbolBatch) publishFiles() error {
	for i := range b.items {
		item := &b.items[i]
		final := filepath.Join(b.store.directory, symbolsPath, item.digest)
		if err := os.Rename(item.tempPath, final); err != nil {
			return fmt.Errorf("name symbol %q: %w", item.name, err)
		}
		item.tempPath = ""
	}
	return nil
}

func (s *Store) writeTempSymbol(name string, content []byte) (string, string, error) {
	sum := sha256.Sum256(content)
	sumText := hex.EncodeToString(sum[:])
	file, err := os.CreateTemp(filepath.Join(s.directory, symbolsPath), ".writing-*")
	if err != nil {
		return "", "", fmt.Errorf("create symbol %q: %w", name, err)
	}
	tempPath := file.Name()
	if _, err := file.Write(content); err != nil {
		_ = file.Close()
		_ = os.Remove(tempPath)
		return "", "", fmt.Errorf("write symbol %q: %w", name, err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(tempPath)
		return "", "", fmt.Errorf("close symbol %q: %w", name, err)
	}
	return sumText, tempPath, nil
}

// SaveSymbol keeps a file under the name of what it describes, replacing the one before.
func (s *Store) SaveSymbol(ctx context.Context, name, kind string, content []byte) error {
	batch := s.NewSymbolBatch()
	defer batch.Discard()
	if err := batch.Add(name, kind, content); err != nil {
		return err
	}
	return batch.Commit(ctx)
}

func (s *Store) dropUnused(ctx context.Context, sum string) error {
	var used bool
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM symbols WHERE digest IS ?)", sum).
		Scan(&used); err != nil || used {
		return err
	}
	if err := os.Remove(filepath.Join(s.directory, symbolsPath, sum)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove replaced symbol: %w", err)
	}
	return nil
}

// SourceMap reads the source map of a built file, [fs.ErrNotExist] when none was uploaded.
func (s *Store) SourceMap(name string) ([]byte, error) {
	var sum string
	err := s.db.QueryRowContext(context.Background(),
		"SELECT digest FROM symbols WHERE name IS ? AND kind IS ?", name, KindSourceMap).Scan(&sum)
	if errors.Is(missing(err), ErrNotFound) {
		return nil, fs.ErrNotExist
	}
	if err != nil {
		return nil, fmt.Errorf("look for symbol %q: %w", name, err)
	}
	file, err := os.Open(filepath.Join(s.directory, symbolsPath, sum))
	if err != nil {
		return nil, fmt.Errorf("open symbol %q: %w", name, err)
	}
	defer file.Close()
	return io.ReadAll(file)
}

// Symbols lists the latest uploads, newest first.
func (s *Store) Symbols(ctx context.Context) ([]Symbol, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT name, kind, size, created FROM symbols ORDER BY created DESC, name LIMIT 200")
	if err != nil {
		return nil, fmt.Errorf("list symbols: %w", err)
	}
	defer rows.Close()
	all := []Symbol{}
	for rows.Next() {
		var each Symbol
		var created int64
		if err := rows.Scan(&each.Name, &each.Kind, &each.Size, &created); err != nil {
			return nil, fmt.Errorf("read symbol: %w", err)
		}
		each.Created = time.Unix(created, 0).UTC()
		all = append(all, each)
	}
	return all, rows.Err()
}
