package e2e_test

import (
	"context"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A server systemd starts with a socket, as one in a namespace with no network of its own is started, takes requests
// on that socket alone, and reads callers' addresses from the proxy in front of it.
func TestSocketActivation(t *testing.T) {
	t.Parallel()
	// A Unix socket's path is short: 104 bytes on macOS.
	socket := filepath.Join(t.TempDir(), "k")
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	unix, _ := listener.(*net.UnixListener)
	unix.SetUnlinkOnClose(false)
	passed, err := unix.File()
	if err != nil {
		t.Fatal(err)
	}

	s := &server{t: t, data: t.TempDir(), home: t.TempDir(), client: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}}}
	// systemd sets LISTEN_PID to the service's own process ID: the shell's, which exec keeps.
	process := exec.CommandContext(context.Background(), "sh", "-c", `export LISTEN_PID=$$ LISTEN_FDS=1; exec "$0" "$@"`,
		binary, "serve", "--data", s.data, "--base", "http://kaput.test", "--trust-proxy")
	process.ExtraFiles = []*os.File{passed}
	expect(t, "listens on", s.start(process), socket)
	_ = passed.Close()
	_ = listener.Close()
	s.address = "kaput.test"
	s.signIn()

	sent := s.do("", http.MethodPost, "/v1/reports", http.Header{"X-Forwarded-For": {"203.0.113.7"}}, object{
		"platform": "linux", "errors": []object{{"type": "StateError", "place": "checkout: paying"}},
	})
	expect(t, "report taken", sent.status, http.StatusNoContent)
	issues := read[[]issue](s, "/api/issues")
	expect(t, "issues", len(issues), 1)
	expect(t, "type", issues[0].Type, "StateError")
}
