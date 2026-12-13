package e2e_test

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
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
