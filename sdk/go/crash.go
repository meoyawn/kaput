package kaput

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"runtime/debug"
	"strings"

	"github.com/meoyawn/kaput/sdk/go/internal/openapi"
)

const (
	// mostCrash is how much of the last run's crash output is read.
	mostCrash = 1 << 20
	// crashFileMode keeps the crash output the user's alone.
	crashFileMode = 0o600
)

// recovered is what the runtime adds to a panic's line when something recovered it and panicked again.
var recovered = regexp.MustCompile(` \[recovered[^\]]*\]$`)

// crashRun is the first line of a crash output file: the run that might crash into it.
type crashRun struct {
	Version string `json:"version,omitempty"`
	Build   string `json:"build,omitempty"`
}

// CrashOutput keeps what the Go runtime prints as the program dies in the file at path, and reports what the file
// kept of the last run as a crash, under that run's version and build: so a fatal panic or error, in any goroutine,
// reaches the server the next time the program starts. It takes over the process's one crash output
// (runtime/debug.SetCrashOutput); the runtime still prints to standard error as well.
func (k *Kaput) CrashOutput(path string) error {
	if k == nil {
		return nil
	}
	last, err := readCrash(path)
	if err != nil {
		return err
	}
	if last != nil {
		k.sendCrash(*last)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, crashFileMode)
	if err != nil {
		return err
	}
	defer file.Close()
	run, err := json.Marshal(crashRun{Version: value(k.base.Version), Build: value(k.base.Build)})
	if err != nil {
		return err
	}
	if _, err := file.Write(append(run, '\n')); err != nil {
		return err
	}
	return debug.SetCrashOutput(file, debug.CrashOptions{})
}

// readCrash reads the report of the crash the file at path kept, if it kept one.
func readCrash(path string) (*openapi.Report, error) {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	reader := bufio.NewReader(io.LimitReader(file, mostCrash))
	first, err := reader.ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	var run crashRun
	output := first
	if json.Unmarshal(first, &run) == nil {
		output = nil
	}
	rest, err := io.ReadAll(reader)
	if err != nil {
		return nil, err
	}
	output = append(output, rest...)
	if len(bytes.TrimSpace(output)) == 0 {
		return nil, nil
	}
	return &openapi.Report{
		Version: optional(cut(run.Version, versionLength)),
		Build:   optional(cut(run.Build, buildLength)),
		Errors:  []openapi.ReportedError{crashed(string(output))},
	}, nil
}

// crashed reads what the runtime printed as the program died: the panic or fatal error, and the stack of the goroutine
// that ran into it.
func crashed(output string) openapi.ReportedError {
	lines := strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n")
	errorType, message := "crash", ""
	for _, line := range lines {
		if said, ok := strings.CutPrefix(line, "panic: "); ok {
			errorType, message = "panic", recovered.ReplaceAllString(said, "")
			break
		}
		if said, ok := strings.CutPrefix(line, "fatal error: "); ok {
			errorType, message = "fatal error", said
			break
		}
	}
	if said, ok := strings.CutPrefix(message, "runtime error: "); ok {
		errorType, message = "runtime.Error", said
	}
	var stack []string
	for _, line := range lines {
		if len(stack) == 0 && !strings.HasPrefix(line, "goroutine ") {
			continue
		}
		if strings.TrimSpace(line) == "" {
			break
		}
		stack = append(stack, line)
	}
	kind, handled := KindCrash, false
	return openapi.ReportedError{
		Kind:    &kind,
		Type:    errorType,
		Message: optional(message),
		Stack:   optional(cut(strings.Join(stack, "\n"), stackLength)),
		Handled: &handled,
	}
}

// sendCrash sends a crash of an earlier run at once, on its own, under that run's version and build.
func (k *Kaput) sendCrash(report openapi.Report) {
	if !k.allowed() {
		return
	}
	crash := report.Errors[0]
	crash.Message = optional(cut(k.scrub(value(crash.Message)), messageLength))
	sent := k.base
	sent.Version, sent.Build, sent.Errors = report.Version, report.Build, []openapi.ReportedError{crash}
	k.lock.Lock()
	defer k.lock.Unlock()
	if k.closed {
		return
	}
	k.sending.Add(1)
	go func() {
		defer k.sending.Done()
		k.postReport(k.stopping, sent)
	}()
}
