package e2e_test

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// example runs one of the SDKs' example programs, which runs into an error and reports it to the server.
func (s *server) example(directory, program string, args ...string) {
	s.t.Helper()
	if _, err := exec.LookPath(program); err != nil {
		s.t.Skipf("%s is not installed", program)
	}
	command := exec.CommandContext(context.Background(), program, append(args, s.url())...)
	command.Dir = directory
	command.Stderr = os.Stderr
	if output, err := command.Output(); err != nil {
		s.t.Fatalf("%s %v: %v\n%s", program, args, err, output)
	}
}

// The Dart SDK sends the same error many times as one with a count, and only its message's first line.
func TestDartSDK(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	s.example("../sdk/dart", "dart", "run", "example/report.dart")

	issues := read[[]issue](s, "/api/issues")
	expect(t, "issues", len(issues), 1)
	expect(t, "type", issues[0].Type, "StateError")
	expect(t, "message", issues[0].Message, "Bad state: The basket is empty")
	expect(t, "place", issues[0].Place, "checkout: paying")
	expect(t, "times", issues[0].Count, 3)
	if !strings.HasPrefix(issues[0].Top, "checkout (") || !strings.Contains(issues[0].Top, "example/report.dart:18") {
		t.Fatalf("top frame: %q", issues[0].Top)
	}
	one := read[detail](s, "/api/issues/"+itoa(issues[0].ID))
	expect(t, "version", one.Reports[0].Version, "1.2.3")
	expect(t, "build", one.Reports[0].Build, "abc1234")
	expect(t, "platform", one.Reports[0].Platform, "linux")

	// A hang report with diagnostic context uses the same Dart SDK.
	s.example("../sdk/dart", "dart", "run", "example/hang.dart")
	all := read[[]issue](s, "/api/issues")
	expect(t, "issues with hang", len(all), 2)
	hang := all[0]
	if hang.Kind != "hang" {
		hang = all[1]
	}
	expect(t, "hang kind", hang.Kind, "hang")
	expect(t, "hang type", hang.Type, "PlaybackSilent")
	hangDetail := read[detail](s, "/api/issues/"+itoa(hang.ID))
	expect(t, "hang context reason", hangDetail.Reports[0].Context["reason"], "audio_silent")
}

// The browser SDK's reports read the same, with V8's frames.
func TestBrowserSDK(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat("../sdk/browser/dist/index.js"); err != nil {
		t.Skip("the browser SDK is not built: moon run :browser")
	}
	s := newServer(t)
	s.example("../sdk/browser", "node", "example/report.mjs")

	issues := read[[]issue](s, "/api/issues")
	expect(t, "issues", len(issues), 1)
	expect(t, "type", issues[0].Type, "TypeError")
	expect(t, "place", issues[0].Place, "basket: adding")
	expect(t, "times", issues[0].Count, 2)
	expectContains(t, "message", issues[0].Message, "Cannot read properties of undefined")
	expectContains(t, "top frame", issues[0].Top, "addToBasket (file://")
	one := read[detail](s, "/api/issues/"+itoa(issues[0].ID))
	expect(t, "source", one.Reports[0].Platform, "web")
	expect(t, "version", one.Reports[0].Version, "2.0.0")

	// Server runtimes override platform, source, system and handled via the same SDK.
	s.example("../sdk/browser", "node", "--input-type=module", "-e", `
		import { kaput } from "./dist/index.js"
		const tracker = kaput({
			server: process.argv[1],
			source: "backend",
			platform: "linux",
			version: "2026.12.13.1900",
			build: "backend-abc",
			system: "Node",
			uncaught: false,
		})
		tracker.report(new RangeError("pool exhausted"), "POST /sync", {
			handled: false,
			kind: "hang",
			context: { queueDepth: 12, state: "blocked" },
		})
		await tracker.close()
	`)
	backend := read[[]issue](s, "/api/issues?source=backend")
	expect(t, "backend issue", len(backend), 1)
	expect(t, "backend kind", backend[0].Kind, "hang")
	expect(t, "backend type", backend[0].Type, "RangeError")
	backendDetail := read[detail](s, "/api/issues/"+itoa(backend[0].ID))
	expect(t, "backend platform", backendDetail.Reports[0].Platform, "linux")
	expect(t, "backend system", backendDetail.Reports[0].System, "Node")
	expect(t, "backend handled", backendDetail.Reports[0].Handled, false)
	expect(t, "backend context state", backendDetail.Reports[0].Context["state"], "blocked")
}

// The Go SDK files an error by its type and place, with the home folder cut out of its message; a recovered panic by
// where it panicked, past the frames that recovered it; and a crash in a goroutine, which the runtime kept, the next
// time the program runs, under the version that crashed.
func TestGoSDK(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not installed")
	}
	s := newServer(t)
	program := filepath.Join(t.TempDir(), "example")
	build := exec.CommandContext(context.Background(), "go", "build", "-o", program, "./example")
	build.Dir = "../sdk/go"
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the Go example: %v\n%s", err, output)
	}
	crash := filepath.Join(t.TempDir(), "crash.log")
	if err := exec.CommandContext(context.Background(), program, "-crash", crash, "-die", s.url()).Run(); err == nil {
		t.Fatal("the Go example lived through its panic")
	}
	if output, err := exec.CommandContext(context.Background(), program, "-crash", crash, s.url()).
		CombinedOutput(); err != nil {
		t.Fatalf("the Go example: %v\n%s", err, output)
	}

	byType := map[string]issue{}
	for _, each := range read[[]issue](s, "/api/issues") {
		byType[each.Type] = each
	}
	expect(t, "issues", len(byType), 3)

	missing := byType["fs.PathError"]
	expect(t, "place", missing.Place, "basket: loading")
	expect(t, "times", missing.Count, 3)
	expect(t, "message", missing.Message, "load basket: open ~/kaput-example/basket.json: no such file or directory")

	panicked := byType["panic"]
	expect(t, "panic message", panicked.Message, "the basket is empty")
	if !strings.HasPrefix(panicked.Top, "main.checkout (") || !strings.Contains(panicked.Top, "example/main.go:") {
		t.Fatalf("panic's top frame: %q", panicked.Top)
	}

	crashed := byType["runtime.Error"]
	expect(t, "crash kind", crashed.Kind, "crash")
	expect(t, "crash message", crashed.Message, "index out of range [3] with length 0")
	expectContains(t, "crash's top frame", crashed.Top, "main.total (")
	one := read[detail](s, "/api/issues/"+itoa(crashed.ID))
	expect(t, "crash version", one.Reports[0].Version, "1.2.3")
	expect(t, "crash build", one.Reports[0].Build, "abc1234")
	expect(t, "crash handled", one.Reports[0].Handled, false)
	expect(t, "crash platform", one.Reports[0].Platform, "linux")
}

// A Go program that quits stops sending at the deadline it gave, even to a server that takes its reports and never
// answers: a crash of the last run on its way, and the errors that wait.
func TestGoSDKShutdownGivesUp(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not installed")
	}
	silent, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = silent.Close() })
	go func() {
		var held []net.Conn
		defer func() {
			for _, each := range held {
				_ = each.Close()
			}
		}()
		for {
			connection, err := silent.Accept()
			if err != nil {
				return
			}
			held = append(held, connection)
		}
	}()
	program := filepath.Join(t.TempDir(), "example")
	build := exec.CommandContext(context.Background(), "go", "build", "-o", program, "./example")
	build.Dir = "../sdk/go"
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the Go example: %v\n%s", err, output)
	}
	server := "http://" + silent.Addr().String()
	crash := filepath.Join(t.TempDir(), "crash.log")
	if err := exec.CommandContext(context.Background(), program, "-crash", crash, "-die", server).Run(); err == nil {
		t.Fatal("the Go example lived through its panic")
	}
	started := time.Now()
	output, err := exec.CommandContext(t.Context(), program, "-crash", crash, "-shutdown", "300ms", server).
		CombinedOutput()
	if err != nil {
		t.Fatalf("the Go example: %v\n%s", err, output)
	}
	if took := time.Since(started); took > 3*time.Second {
		t.Fatalf("quitting took %v against a server that never answers", took)
	}
}
