// Package remote is the command line's side of a kaput server somewhere else.
package remote

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"
)

const (
	ownerOnlyDirectory = 0o700
	ownerOnlyFile      = 0o600
	callTimeout        = 10 * time.Minute
	maxAnswer          = 64 << 20
	// maxBatchFiles and maxBatchBytes keep each symbol archive well under the server's limits.
	maxBatchFiles     = 1000
	maxBatchBytes     = 128 << 20
	uploadConcurrency = 8
)

// Settings are where the server is and the key that opens it.
type Settings struct {
	URL string `json:"url"`
	Key string `json:"key"`
}

// settingsPath is the file `kaput login` writes.
func settingsPath() (string, error) {
	directory, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("find the settings directory: %w", err)
	}
	return filepath.Join(directory, "kaput", "settings.json"), nil
}

// Load reads the settings: the environment's KAPUT_URL and KAPUT_KEY, which CI sets, over the file
// `kaput login` wrote.
func Load(environment func(string) string) (*Settings, error) {
	settings := &Settings{}
	path, err := settingsPath()
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err == nil {
		if err := json.Unmarshal(raw, settings); err != nil {
			return nil, fmt.Errorf("read settings %q: %w", path, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read settings %q: %w", path, err)
	}
	if given := environment("KAPUT_URL"); given != "" {
		settings.URL = given
	}
	if given := environment("KAPUT_KEY"); given != "" {
		settings.Key = given
	}
	return settings, nil
}

// Save writes the settings for this user alone.
func (s *Settings) Save() error {
	path, err := settingsPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), ownerOnlyDirectory); err != nil {
		return fmt.Errorf("make settings directory for %q: %w", path, err)
	}
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("write settings: %w", err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), ownerOnlyFile); err != nil {
		return fmt.Errorf("write settings %q: %w", path, err)
	}
	return nil
}

// Forget removes the settings file.
func Forget() error {
	path, err := settingsPath()
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove settings %q: %w", path, err)
	}
	return nil
}

// Client calls a server.
type Client struct {
	base *url.URL
	key  string
	http *http.Client
}

// NewClient prepares calls to the server at an origin, with a key or none.
func NewClient(origin, key string) (*Client, error) {
	base, err := url.Parse(origin)
	if err != nil || base.Host == "" || (base.Scheme != "https" && base.Scheme != "http") {
		return nil, fmt.Errorf("server %q must be an origin, such as https://errors.example.com", origin)
	}
	return &Client{base: base, key: key, http: &http.Client{Timeout: callTimeout}}, nil
}

// Connect prepares calls with the settings, which must be whole.
func Connect(settings *Settings) (*Client, error) {
	if settings.URL == "" || settings.Key == "" {
		return nil, errors.New("not signed in: run `kaput login URL`, or set KAPUT_URL and KAPUT_KEY")
	}
	return NewClient(settings.URL, settings.Key)
}

// refused is what the server said no with.
type refused struct {
	Status  int
	Message string
}

func (r *refused) Error() string { return fmt.Sprintf("the server said %d: %s", r.Status, r.Message) }

// call sends a request and reads the JSON answer into a value, when there is one to read.
func (c *Client) call(ctx context.Context, method, path string, body io.Reader, header http.Header, into any) error {
	request, err := http.NewRequestWithContext(ctx, method, c.base.JoinPath(path).String(), body)
	if err != nil {
		return fmt.Errorf("prepare %s %s: %w", method, path, err)
	}
	maps.Copy(request.Header, header)
	if c.key != "" {
		request.Header.Set("Authorization", "Bearer "+c.key)
	}
	answer, err := c.http.Do(request)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer answer.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(answer.Body, maxAnswer))
	if err != nil {
		return fmt.Errorf("read the answer to %s %s: %w", method, path, err)
	}
	if answer.StatusCode >= http.StatusBadRequest {
		var said struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(raw, &said); err != nil || said.Error == "" {
			said.Error = strings.TrimSpace(string(raw))
		}
		return &refused{answer.StatusCode, said.Error}
	}
	if into == nil || len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return fmt.Errorf("read the answer to %s %s: %w", method, path, err)
	}
	return nil
}

func (c *Client) get(ctx context.Context, path string, query url.Values, into any) error {
	if len(query) > 0 {
		at := *c.base
		at.RawQuery = query.Encode()
		return (&Client{base: &at, key: c.key, http: c.http}).call(ctx, http.MethodGet, path, nil, nil, into)
	}
	return c.call(ctx, http.MethodGet, path, nil, nil, into)
}

func (c *Client) send(ctx context.Context, method, path string, body, into any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("write the body of %s %s: %w", method, path, err)
	}
	return c.call(ctx, method, path, bytes.NewReader(raw), http.Header{"Content-Type": {"application/json"}}, into)
}

// SourceMap is a local source map file and the built file name it describes.
type SourceMap struct {
	Name string
	Path string
}

// UploadSourceMap sends a source map, packed, under the name of the built file it describes.
func (c *Client) UploadSourceMap(ctx context.Context, name, path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read source map %q: %w", path, err)
	}
	var packed bytes.Buffer
	packer := gzip.NewWriter(&packed)
	if _, err := packer.Write(raw); err != nil {
		return fmt.Errorf("pack source map %q: %w", path, err)
	}
	if err := packer.Close(); err != nil {
		return fmt.Errorf("pack source map %q: %w", path, err)
	}
	return c.call(ctx, http.MethodPut, "/v1/symbols/"+url.PathEscape(name), &packed,
		http.Header{"Content-Type": {"application/json"}, "Content-Encoding": {"gzip"}}, nil)
}

// UploadSourceMaps sends source maps together in one gzipped tar archive.
func (c *Client) UploadSourceMaps(ctx context.Context, files []SourceMap) error {
	var packed bytes.Buffer
	packer := gzip.NewWriter(&packed)
	archive := tar.NewWriter(packer)
	for _, each := range files {
		if err := writeTarEntry(archive, each.Name, each.Path); err != nil {
			return err
		}
	}
	if err := archive.Close(); err != nil {
		return fmt.Errorf("finish source map archive: %w", err)
	}
	if err := packer.Close(); err != nil {
		return fmt.Errorf("pack source map archive: %w", err)
	}
	return c.call(ctx, http.MethodPost, "/v1/symbols", &packed,
		http.Header{"Content-Type": {"application/x-tar"}, "Content-Encoding": {"gzip"}}, nil)
}

func writeTarEntry(archive *tar.Writer, name, path string) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("read source map %q: %w", path, err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("stat source map %q: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("source map %q is not a regular file", path)
	}
	if err := archive.WriteHeader(&tar.Header{
		Name:     name,
		Mode:     ownerOnlyFile,
		Size:     info.Size(),
		Typeflag: tar.TypeReg,
	}); err != nil {
		return fmt.Errorf("pack source map %q: %w", path, err)
	}
	if _, err := io.CopyN(archive, file, info.Size()); err != nil {
		return fmt.Errorf("pack source map %q: %w", path, err)
	}
	return nil
}

func (c *Client) uploadSourceMapsConcurrently(ctx context.Context, files []SourceMap) error {
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(uploadConcurrency)
	for _, each := range files {
		group.Go(func() error {
			return c.UploadSourceMap(groupCtx, each.Name, each.Path)
		})
	}
	return group.Wait()
}

func splitSymbolBatches(files []SourceMap) ([][]SourceMap, error) {
	var batches [][]SourceMap
	var current []SourceMap
	var currentBytes int64
	for _, each := range files {
		info, err := os.Stat(each.Path)
		if err != nil {
			return nil, fmt.Errorf("stat source map %q: %w", each.Path, err)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("source map %q is not a regular file", each.Path)
		}
		size := info.Size()
		if size > maxBatchBytes {
			if len(current) > 0 {
				batches = append(batches, current)
				current, currentBytes = nil, 0
			}
			batches = append(batches, []SourceMap{each})
			continue
		}
		if len(current) >= maxBatchFiles || currentBytes+size > maxBatchBytes {
			batches = append(batches, current)
			current, currentBytes = nil, 0
		}
		current = append(current, each)
		currentBytes += size
	}
	if len(current) > 0 {
		batches = append(batches, current)
	}
	return batches, nil
}
