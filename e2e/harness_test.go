// Package e2e drives the real binary: its server over HTTP, and its command line as a person or CI would.
package e2e_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const startTimeout = 20 * time.Second

var binary string

func TestMain(m *testing.M) {
	os.Exit(buildAndRun(m))
}

func buildAndRun(m *testing.M) int {
	directory, err := os.MkdirTemp("", "kaput-e2e-")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(directory)
	binary = filepath.Join(directory, "kaput")
	build := exec.CommandContext(context.Background(), "go", "build", "-o", binary, "../cmd/kaput")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		panic(fmt.Errorf("build kaput: %w", err))
	}
	return m.Run()
}

type object = map[string]any

// server is one running kaput with its own data, and a signed-in owner.
type server struct {
	t       *testing.T
	data    string
	address string
	// owner is the dashboard's cookie.
	owner string
	// home is where a command line run by this test keeps its settings.
	home string
	// client reaches the server where it listens.
	client *http.Client
}

func newServer(t *testing.T) *server {
	t.Helper()
	s := &server{t: t, data: t.TempDir(), home: t.TempDir(), client: &http.Client{}}
	s.address = s.start(exec.CommandContext(context.Background(), binary, "serve", "--data", s.data,
		"--base", "http://kaput.test", "--listen", "127.0.0.1:0", "--trust-proxy"))
	s.signIn()
	return s
}

// start runs the server's process and waits for it to say where it listens.
func (s *server) start(process *exec.Cmd) string {
	t := s.t
	t.Helper()
	logs, err := process.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = process.Process.Signal(syscall.SIGTERM)
		var exit *exec.ExitError
		if err := process.Wait(); err != nil && !errors.As(err, &exit) {
			t.Error(err)
		}
	})
	lines, found := bufio.NewScanner(logs), make(chan string, 1)
	go func() {
		for lines.Scan() {
			var line struct{ Address, Level string }
			if err := json.Unmarshal(lines.Bytes(), &line); err != nil || line.Level != "INFO" {
				fmt.Fprintln(os.Stderr, lines.Text())
			}
			if line.Address != "" {
				found <- line.Address
			}
		}
	}()
	select {
	case address := <-found:
		return address
	case <-time.After(startTimeout):
		t.Fatal("the server did not start")
		return ""
	}
}

// signIn signs the owner in with a new owner key.
func (s *server) signIn() {
	s.t.Helper()
	key := s.run(nil, "owner", "--data", s.data)
	signedIn := s.do("", http.MethodPost, "/api/sign-in", nil, object{"key": key})
	expect(s.t, "owner signs in", signedIn.status, http.StatusOK)
	s.owner = strings.Split(signedIn.header.Get("Set-Cookie"), ";")[0]
}

func (s *server) url() string { return "http://" + s.address }

// run runs the command line as someone whose settings are in the test's own folder.
func (s *server) run(environment []string, args ...string) string {
	s.t.Helper()
	output, err := s.command(environment, args...).Output()
	if err != nil {
		s.t.Fatalf("kaput %v: %v\n%s", args, err, output)
	}
	return strings.TrimSpace(string(output))
}

func (s *server) command(environment []string, args ...string) *exec.Cmd {
	command := exec.CommandContext(s.t.Context(), binary, args...)
	command.Env = append([]string{"HOME=" + s.home, "XDG_CONFIG_HOME=" + s.home, "CI=1"}, environment...)
	command.Stderr = os.Stderr
	return command
}

// as is the environment CI gives the command line.
func (s *server) as(key string) []string {
	return []string{"KAPUT_URL=" + s.url(), "KAPUT_KEY=" + key}
}

type answer struct {
	status int
	header http.Header
	body   []byte
}

// do calls the server with a cookie ("name=value"), a key, or neither.
func (s *server) do(credential, method, path string, header http.Header, body any) answer {
	s.t.Helper()
	var sent io.Reader
	switch given := body.(type) {
	case nil:
	case []byte:
		sent = bytes.NewReader(given)
	default:
		raw, err := json.Marshal(body)
		if err != nil {
			s.t.Fatal(err)
		}
		sent = bytes.NewReader(raw)
	}
	request, err := http.NewRequestWithContext(s.t.Context(), method, s.url()+path, sent)
	if err != nil {
		s.t.Fatal(err)
	}
	maps.Copy(request.Header, header)
	switch {
	case strings.Contains(credential, "="):
		request.Header.Set("Cookie", credential)
	case credential != "":
		request.Header.Set("Authorization", "Bearer "+credential)
	}
	response, err := s.client.Do(request)
	if err != nil {
		s.t.Fatal(err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		s.t.Fatal(err)
	}
	return answer{response.StatusCode, response.Header, raw}
}

// read gets a path as the owner and decodes the answer.
func read[T any](s *server, path string) T {
	s.t.Helper()
	got := s.do(s.owner, http.MethodGet, path, nil, nil)
	if got.status != http.StatusOK {
		s.t.Fatalf("GET %s: %d %s", path, got.status, got.body)
	}
	var into T
	if err := json.Unmarshal(got.body, &into); err != nil {
		s.t.Fatalf("GET %s: %v in %s", path, err, got.body)
	}
	return into
}

// newKey makes a key in the dashboard and returns its secret.
func (s *server) newKey(name, scope string) string {
	s.t.Helper()
	made := s.do(s.owner, http.MethodPost, "/api/keys", nil, object{"name": name, "scope": scope})
	expect(s.t, "key "+name, made.status, http.StatusOK)
	var key struct{ Secret string }
	if err := json.Unmarshal(made.body, &key); err != nil {
		s.t.Fatal(err)
	}
	return key.Secret
}

// report sends errors as a program would, from a network of its own.
func (s *server) report(body object) {
	s.t.Helper()
	sent := s.do("", http.MethodPost, "/v1/reports", nil, body)
	if sent.status != http.StatusNoContent {
		s.t.Fatalf("report: %d %s", sent.status, sent.body)
	}
}

type issue struct {
	ID           int64
	Kind         string
	Type         string
	Message      string
	Place        string
	Top          string
	State        string
	FixedIn      string
	FirstVersion string
	LastVersion  string
	Count        int
}

type frame struct {
	Function string
	File     string
	Line     int
	Column   int
	Resolved bool
}

type detail struct {
	issue

	Platforms []struct {
		Name  string
		Count int
	}
	Reports []struct {
		Platform string
		Version  string
		Build    string
		System   string
		Handled  bool
		Frames   []frame
		Count    int
		Context  map[string]any
	}
	Builds map[string]struct{ Revision, Repository string }
}

func expect[T comparable](t *testing.T, what string, got, want T) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: got %v, want %v", what, got, want)
	}
}

func expectContains(t *testing.T, what, text, part string) {
	t.Helper()
	if !strings.Contains(text, part) {
		t.Fatalf("%s: %q is not in:\n%s", what, part, text)
	}
}
