// Package kaput reports the errors a Go program runs into to a kaput server (POST /v1/reports of its openapi.yaml).
// Import it by name, since formatters guess a package's name from its path's last element:
//
//	import kaput "github.com/meoyawn/kaput/sdk/go"
//
//	server, _ := url.Parse("https://errors.example.com")
//	reporter := kaput.New(server, kaput.Options{Version: "1.2.0", Build: commit})
//	defer reporter.Close()
//	_ = reporter.CrashOutput(filepath.Join(dataDir, "crash.log")) // fatal panics, reported on the next start
//	...
//	reporter.Report(err, kaput.Details{Place: "checkout: paying"})
//
// It sends nothing that says who runs the program: no ID of the install or the person. What an error's message may say
// of them is the program's to cut out, with [Options.Scrub]; the default, [Scrub], writes the home folder as ~.
package kaput

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/meoyawn/kaput/sdk/go/internal/openapi"
)

// Kind tells errors, crashes and hangs apart.
type Kind = openapi.Kind

// The kinds of reports.
const (
	// KindError is an error the program's own code ran into and lived.
	KindError = openapi.KindError
	// KindCrash is one the process died of.
	KindCrash = openapi.KindCrash
	// KindHang is the program having stopped answering.
	KindHang = openapi.KindHang
)

// What the server takes of each field (ReportedError and Report in its openapi.yaml, which internal/openapi is
// generated from).
const (
	mostAtOnce    = 20
	sourceLength  = 40
	versionLength = 40
	buildLength   = 64
	systemLength  = 60
	typeLength    = 100
	messageLength = 500
	placeLength   = 200
	stackLength   = 16000
	contextLength = 16000
	sendTimeout   = 30 * time.Second
	readBack      = 4096

	defaultGather      = 5 * time.Second
	defaultApart       = time.Minute
	defaultMostWaiting = 60
)

// Options say what a [Kaput] tells of the program, and how often it sends.
type Options struct {
	// Source is which part of the product this is; app when empty.
	Source string
	// Platform is one of macos, windows, linux, ios, android and web; the running system's when empty.
	Platform string
	// Version is the program's version, such as 1.2.0.
	Version string
	// Build is the build's ID, as its CI gave it to `kaput build`, such as its commit.
	Build string
	// System is the system it runs on, such as "Windows 11 arm64".
	System string
	// Client sends the reports: one that gives up after 30 seconds when nil.
	Client *http.Client
	// Allowed says whether reports may go, now: asked for every error and again before sending. Always, when nil.
	Allowed func() bool
	// Scrub cuts out of a message, and of a place, what could say who runs the program or what they do with it.
	// [Scrub] when nil.
	Scrub func(text string) string
	// Gather is how long errors wait for others to go with them: 5 seconds when zero.
	Gather time.Duration
	// Apart is how close together reports go at most: a minute when zero.
	Apart time.Duration
	// MostWaiting is how many different errors wait at most; more are dropped. 60 when zero.
	MostWaiting int
}

// Details say more of an error than the error itself does. The zero value says nothing more.
type Details struct {
	// Kind is KindError when empty.
	Kind Kind
	// Place is the part of the program that ran into it, and what it was doing, such as "checkout: paying".
	Place string
	// Unhandled says nothing caught the error.
	Unhandled bool
	// Type is the error's kind, in place of its Go type's name.
	Type string
	// Message is what to say of it in place of its own text, already fit to send: Scrub leaves it alone.
	Message string
	// Stack is the stack as Go prints it, as runtime/debug.Stack returns it: none when empty. Go's errors carry no
	// stack, so without one an error is filed under its type and its place.
	Stack []byte
	// Context is a structured diagnostic snapshot, up to 16 KiB as JSON, that says nothing of who runs the program.
	Context map[string]any
}

// Kaput sends errors to a kaput server: the same one many times as one with a count, and not more often than
// [Options.Apart]. Its methods are safe to call from many goroutines, and never fail: what can't go is dropped. A nil
// *Kaput reports nothing, for a program that reports only when it is set up to.
type Kaput struct {
	endpoint    string
	base        openapi.Report
	client      *http.Client
	allowed     func() bool
	scrub       func(string) string
	gather      time.Duration
	apart       time.Duration
	mostWaiting int

	lock sync.Mutex
	// waiting is what waits to be sent, by what tells one error from another; order has its keys, oldest first.
	waiting map[string]*openapi.ReportedError
	order   []string
	timer   *time.Timer
	sent    time.Time
	closed  bool
	// sending counts the reports on their way, which Shutdown waits for.
	sending sync.WaitGroup
	// stopping is what reports on their way are sent under; abort ends them.
	stopping context.Context //nolint:containedctx // Reports on their way outlive what queued them; Shutdown ends them.
	abort    context.CancelFunc
}

// New makes a Kaput that sends to the server at its origin, such as https://errors.example.com.
func New(server *url.URL, options Options) *Kaput {
	k := &Kaput{
		endpoint:    server.ResolveReference(&url.URL{Path: "/v1/reports"}).String(),
		client:      options.Client,
		allowed:     options.Allowed,
		scrub:       options.Scrub,
		gather:      options.Gather,
		apart:       options.Apart,
		mostWaiting: options.MostWaiting,
		waiting:     map[string]*openapi.ReportedError{},
	}
	if k.client == nil {
		k.client = &http.Client{Timeout: sendTimeout}
		// Its own connections, for Shutdown to close.
		if transport, ok := http.DefaultTransport.(*http.Transport); ok {
			k.client.Transport = transport.Clone()
		}
	}
	k.stopping, k.abort = context.WithCancel(context.Background())
	if k.allowed == nil {
		k.allowed = func() bool { return true }
	}
	if k.scrub == nil {
		k.scrub = Scrub
	}
	if k.gather <= 0 {
		k.gather = defaultGather
	}
	if k.apart <= 0 {
		k.apart = defaultApart
	}
	if k.mostWaiting <= 0 {
		k.mostWaiting = defaultMostWaiting
	}
	source := options.Source
	if source == "" {
		source = "app"
	}
	platform := options.Platform
	if platform == "" {
		platform = hostPlatform()
	}
	k.base = openapi.Report{
		Source:   optional(cut(source, sourceLength)),
		Platform: openapi.Platform(platform),
		Version:  optional(cut(options.Version, versionLength)),
		Build:    optional(cut(options.Build, buildLength)),
		System:   optional(cut(options.System, systemLength)),
	}
	return k
}

// Report files an error, with what details says of it. A nil error is reported only when details name its type.
func (k *Kaput) Report(err error, details Details) {
	if k == nil {
		return
	}
	errorType, said := k.describe(err, details)
	if errorType == "" {
		return
	}
	reported := openapi.ReportedError{
		Type:    cut(errorType, typeLength),
		Message: optional(cut(said, messageLength)),
		Context: boundContext(details.Context),
	}
	if reported.Message != nil && *reported.Message == reported.Type {
		// A kind alone is the whole message of many errors.
		reported.Message = nil
	}
	if details.Kind != "" && details.Kind != KindError {
		kind := details.Kind
		reported.Kind = &kind
	}
	if details.Place != "" {
		reported.Place = optional(cut(k.scrub(details.Place), placeLength))
	}
	if len(details.Stack) > 0 {
		reported.Stack = optional(cut(strings.TrimRight(string(details.Stack), "\n"), stackLength))
	}
	if details.Unhandled {
		handled := false
		reported.Handled = &handled
	}
	k.add(reported)
}

// describe is an error's type and what to say of it: what details give, else the error's own, scrubbed.
func (k *Kaput) describe(err error, details Details) (string, string) {
	errorType, said := details.Type, details.Message
	if err != nil && errorType == "" {
		errorType = TypeName(err)
	}
	if err != nil && said == "" {
		said = k.scrub(err.Error())
	}
	return errorType, said
}

func (k *Kaput) add(reported openapi.ReportedError) {
	if !k.allowed() {
		return
	}
	key := strings.Join([]string{
		string(value(reported.Kind)), reported.Type, value(reported.Place), value(reported.Message),
		strconv.FormatBool(reported.Handled == nil),
	}, "\n")
	k.lock.Lock()
	defer k.lock.Unlock()
	if k.closed {
		return
	}
	if before, ok := k.waiting[key]; ok {
		count := max(value(before.Count), 1) + 1
		before.Count = &count
		if reported.Context != nil {
			before.Context = reported.Context
		}
	} else if len(k.order) < k.mostWaiting {
		k.waiting[key] = &reported
		k.order = append(k.order, key)
	}
	k.schedule()
}

// schedule sends what waits once it has gathered, and no sooner than Apart after the last report. The lock is held.
func (k *Kaput) schedule() {
	if k.timer != nil || len(k.order) == 0 || k.closed {
		return
	}
	next := k.gather
	if !k.sent.IsZero() {
		next = max(next, k.apart-time.Since(k.sent))
	}
	k.sending.Add(1)
	k.timer = time.AfterFunc(next, func() {
		defer k.sending.Done()
		k.lock.Lock()
		k.timer = nil
		k.lock.Unlock()
		k.send(k.stopping)
	})
}

// send sends the oldest of what waits, then schedules the rest.
func (k *Kaput) send(ctx context.Context) {
	batch := k.take()
	k.post(ctx, batch)
	k.lock.Lock()
	k.schedule()
	k.lock.Unlock()
}

// take removes up to mostAtOnce of what waits, oldest first, and notes it as sent; all of it, and nothing to send, when
// reports may no longer go.
func (k *Kaput) take() []openapi.ReportedError {
	allowed := k.allowed()
	k.lock.Lock()
	defer k.lock.Unlock()
	if !allowed {
		clear(k.waiting)
		k.order = nil
		return nil
	}
	keys := k.order[:min(len(k.order), mostAtOnce)]
	batch := make([]openapi.ReportedError, 0, len(keys))
	for _, key := range keys {
		batch = append(batch, *k.waiting[key])
		delete(k.waiting, key)
	}
	k.order = k.order[len(keys):]
	if len(batch) > 0 {
		k.sent = time.Now()
	}
	return batch
}

func (k *Kaput) post(ctx context.Context, batch []openapi.ReportedError) {
	if len(batch) == 0 {
		return
	}
	report := k.base
	report.Errors = batch
	k.postReport(ctx, report)
}

func (k *Kaput) postReport(ctx context.Context, report openapi.Report) {
	body, err := json.Marshal(report)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, k.endpoint, bytes.NewReader(body))
	if err != nil {
		return
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := k.client.Do(request)
	if err != nil {
		// Lost: reporting errors must never be one.
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, readBack))
	_ = response.Body.Close()
}

// Flush sends everything that waits, now, in as many reports as it takes, until ctx is done.
func (k *Kaput) Flush(ctx context.Context) {
	if k == nil {
		return
	}
	k.lock.Lock()
	k.stopTimer()
	k.lock.Unlock()
	for ctx.Err() == nil {
		batch := k.take()
		if len(batch) == 0 {
			return
		}
		k.post(ctx, batch)
	}
}

// Shutdown sends everything that waits and stops, giving up on what has not gone once ctx is done: so a program
// that quits never waits on a server it can't reach for longer than it chose. What is reported afterwards is dropped.
// Nothing of the Kaput runs once it returns.
func (k *Kaput) Shutdown(ctx context.Context) {
	if k == nil {
		return
	}
	k.Flush(ctx)
	k.lock.Lock()
	k.closed = true
	k.stopTimer()
	k.lock.Unlock()
	sent := make(chan struct{})
	go func() {
		k.sending.Wait()
		close(sent)
	}()
	select {
	case <-sent:
	case <-ctx.Done():
	}
	k.abort()
	<-sent
	k.client.CloseIdleConnections()
}

// Close is Shutdown, giving up after 30 seconds.
func (k *Kaput) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
	defer cancel()
	k.Shutdown(ctx)
}

// stopTimer cancels the scheduled send, unless it has started. The lock is held.
func (k *Kaput) stopTimer() {
	if k.timer != nil && k.timer.Stop() {
		k.timer = nil
		k.sending.Done()
	}
}

// hostPlatform is the platform the program runs on, as the server names it.
func hostPlatform() string {
	switch runtime.GOOS {
	case "darwin":
		return "macos"
	case "windows", "ios", "android":
		return runtime.GOOS
	case "js", "wasip1":
		return "web"
	default:
		return "linux"
	}
}

// boundContext keeps context within contextLength bytes as JSON: values that aren't JSON as text, then the oldest
// items of its lists, then whole fields, so that reporting never fails the server's check.
func boundContext(context map[string]any) *map[string]any {
	if len(context) == 0 {
		return nil
	}
	clean, keys := asJSON(context)
	fits := func() bool {
		raw, err := json.Marshal(clean)
		return err == nil && len(raw) <= contextLength
	}
	for _, key := range keys {
		list, ok := clean[key].([]any)
		for ok && len(list) > 0 && !fits() {
			list = list[1:]
			clean[key] = list
		}
	}
	for i := len(keys) - 1; i >= 0 && !fits(); i-- {
		delete(clean, keys[i])
	}
	if len(clean) == 0 {
		return nil
	}
	return &clean
}

// asJSON is context as JSON reads it back, so that every list is one to shorten, and a value that isn't JSON is
// its text; with its keys in order.
func asJSON(context map[string]any) (map[string]any, []string) {
	keys := make([]string, 0, len(context))
	clean := make(map[string]any, len(context))
	for key, each := range context {
		var read any
		raw, err := json.Marshal(each)
		if err != nil || json.Unmarshal(raw, &read) != nil {
			read = fmt.Sprint(each)
		}
		clean[key] = read
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return clean, keys
}

// cut keeps text within length characters, ending it with … when it was longer.
func cut(text string, length int) string {
	if utf8.RuneCountInString(text) <= length {
		return text
	}
	runes := []rune(text)
	return string(runes[:length-1]) + "…"
}

func optional[T comparable](given T) *T {
	var zero T
	if given == zero {
		return nil
	}
	return &given
}

func value[T any](given *T) T {
	if given == nil {
		var zero T
		return zero
	}
	return *given
}
