package store

import (
	"context"
	"crypto/sha256"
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

// SaveSymbol keeps a file under the name of what it describes, replacing the one before.
func (s *Store) SaveSymbol(ctx context.Context, name, kind string, content []byte) error {
	sum := sha256.Sum256(content)
	sumText := hex.EncodeToString(sum[:])
	path := filepath.Join(s.directory, symbolsPath, sumText)
	if err := os.WriteFile(path+".writing", content, ownerOnlyFile); err != nil {
		return fmt.Errorf("write symbol %q: %w", name, err)
	}
	if err := os.Rename(path+".writing", path); err != nil {
		return fmt.Errorf("name symbol %q: %w", name, err)
	}
	var before string
	err := s.db.QueryRowContext(ctx, "SELECT digest FROM symbols WHERE name IS ?", name).Scan(&before)
	if err != nil && !errors.Is(missing(err), ErrNotFound) {
		return fmt.Errorf("look for symbol %q: %w", name, err)
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO symbols VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (name) DO UPDATE SET kind = excluded.kind, digest = excluded.digest, size = excluded.size,
			created = excluded.created`,
		name, kind, sumText, len(content), s.now().Unix()); err != nil {
		return fmt.Errorf("save symbol %q: %w", name, err)
	}
	if before != "" && before != sumText {
		return s.dropUnused(ctx, before)
	}
	return nil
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
