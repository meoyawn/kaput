package e2e_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// A web build's stacks say positions in files the build made. CI uploads each build's source maps, and from then on
// its reports read as the source does, so the same fault in two builds is one issue.
func TestSourceMaps(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	ci := s.newKey("release workflow", "upload")
	sources := []string{"package:shop/errors.dart", "package:shop/payments.dart", "package:shop/checkout.dart"}
	// dart2js shortens names, and says in its map what each stood for.
	dart2js := object{"x_org_dartlang_dart2js": object{"minified_names": object{"global": "a3X,0", "instance": "yK,1"}}}
	names := []string{"PaymentDeclined", "charge"}

	first := writeSourceMap(t, "main.dart.aaa111.js.map", sources, names, dart2js, []mapping{
		{line: 5343, column: 20, source: 0, sourceLine: 11, sourceColumn: 4, name: -1},
		{line: 106683, column: 10, source: 1, sourceLine: 1278, sourceColumn: 6, name: 1},
	})
	wasm := writeSourceMap(t, "main.dart.wasm.map", sources, nil, nil, []mapping{
		{line: 0, column: 0x17a000, source: 2, sourceLine: 87, sourceColumn: 2, name: -1},
		{line: 0, column: 0x17b000, source: 1, sourceLine: 1278, sourceColumn: 6, name: -1},
	})
	said := s.run(s.as(ci), "build", "8f3c2d1", "--platform", "web", "--version", "1.0.0", "--revision", "8f3c2d1e",
		"--repository", "https://github.com/acme/shop", "--root", "package:shop/=lib/",
		first, wasm+"=main.dart.ccc333.wasm")
	expectContains(t, "what it did", said, "source map of main.dart.aaa111.js")
	expectContains(t, "named after the built file", said, "source map of main.dart.ccc333.wasm")

	const chrome = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) " +
		"Chrome/142.0.0.0 Safari/537.36"
	// Firefox and Safari print a frame as function@file:line:column.
	sent := s.do("", http.MethodPost, "/v1/reports", http.Header{"User-Agent": {chrome}}, object{
		"platform": "web", "version": "1.0.0", "build": "8f3c2d1", "errors": []object{{
			"type": "minified:a3X", "place": "checkout: paying failed after 450ms",
			"stack": "z@https://shop.test/main.dart.aaa111.js:5344:29\n" +
				"b15/$async$yK<@https://shop.test/main.dart.aaa111.js:106684:16\n" +
				"h/s@https://shop.test/main.dart.aaa111.js:6901:64",
		}},
	})
	expect(t, "sent", sent.status, http.StatusNoContent)

	issues := read[[]issue](s, "/api/issues")
	expect(t, "issues", len(issues), 1)
	expect(t, "the type's own name", issues[0].Type, "PaymentDeclined")
	// Named by where it is in the repository, as the build's root says.
	expect(t, "top frame", issues[0].Top, "lib/errors.dart:12")
	one := read[detail](s, "/api/issues/"+itoa(issues[0].ID))
	frames := one.Reports[0].Frames
	expect(t, "thrower", frames[0], frame{File: "lib/errors.dart", Line: 12, Column: 5, Resolved: true})
	expect(t, "caller", frames[1], frame{
		Function: "charge", File: "lib/payments.dart", Line: 1279, Column: 7, Resolved: true,
	})
	expect(t, "nothing maps it", frames[2].Resolved, false)
	expect(t, "browser", one.Reports[0].System, "Chrome on macOS")
	expect(t, "commit", one.Builds["8f3c2d1"].Revision, "8f3c2d1e")

	// The next build's files have other names and other positions: Chrome prints "at function (file:line:column)".
	second := writeSourceMap(t, "main.dart.bbb222.js.map", sources, names, dart2js, []mapping{
		{line: 5400, column: 20, source: 0, sourceLine: 11, sourceColumn: 4, name: -1},
		{line: 107000, column: 10, source: 1, sourceLine: 1290, sourceColumn: 6, name: 1},
	})
	s.run(s.as(ci), "build", "9a0b1c2", "--platform", "web", "--version", "1.0.1",
		"--root", "package:shop/=lib/", second)
	s.report(object{"platform": "web", "version": "1.0.1", "build": "9a0b1c2", "errors": []object{{
		"type": "minified:a3X", "place": "checkout: retry failed",
		"stack": "Error\n    at z (https://shop.test/main.dart.bbb222.js:5401:29)\n" +
			"    at b20.$async$yK (https://shop.test/main.dart.bbb222.js:107001:16)",
	}}})
	issues = read[[]issue](s, "/api/issues")
	expect(t, "still one issue", len(issues), 1)
	expect(t, "times", issues[0].Count, 2)

	// WebAssembly frames carry the function's name and an address in the module, and group with
	// the matching native Dart frame despite dart2wasm's "M." prefix.
	s.run(s.as(ci), "build", "macos-1.0.0", "--platform", "macos", "--version", "1.0.0", "--revision", "8f3c2d1e",
		"--repository", "https://github.com/acme/shop", "--root", "package:shop/=lib/")
	s.report(object{"platform": "macos", "version": "1.0.0", "build": "macos-1.0.0", "errors": []object{{
		"type":  "ReceiptUnavailable",
		"stack": "#0      Checkout.submit (package:shop/checkout.dart:88:7)",
	}}})
	s.report(object{"platform": "web", "version": "1.0.0", "build": "8f3c2d1", "errors": []object{{
		"type": "ReceiptUnavailable",
		"stack": "    at M.Checkout.submit (https://shop.test/main.dart.ccc333.wasm:wasm-function[1470]:0x17a33d)\n" +
			"    at M.closure wrapper at org-dartlang-sdk:///dart-sdk/lib/async/future_impl.dart:815:42 trampoline " +
			"(https://shop.test/main.dart.ccc333.wasm:wasm-function[1517]:0x17b2e6)",
	}}})
	receipts := read[[]issue](s, "/api/issues?q=ReceiptUnavailable")
	expect(t, "wasm issue", len(receipts), 1)
	expect(t, "wasm and native share one issue", receipts[0].Count, 2)
	expect(t, "wasm top", receipts[0].Top, "M.Checkout.submit (lib/checkout.dart:88)")

	// A build with no map stays as it was sent, under an issue of its own kind.
	s.report(object{"platform": "web", "errors": []object{{
		"type": "minified:q1", "place": "sync: tidying", "stack": "f@https://shop.test/main.dart.zzz999.js:1:2",
	}}})
	unread := read[[]issue](s, "/api/issues?q=tidying")
	expect(t, "unreadable issue", len(unread), 1)
	expect(t, "no top frame", unread[0].Top, "")

	expect(t, "not a source map", s.do(ci, http.MethodPut, "/v1/symbols/x.js", nil, []byte("hello")).status,
		http.StatusBadRequest)
	expect(t, "no path in a name", s.do(ci, http.MethodPut, "/v1/symbols/..%2Fx", nil, []byte("{}")).status,
		http.StatusBadRequest)
}

type tarEntry struct {
	name     string
	body     []byte
	typeflag byte
}

func makeTar(t *testing.T, entries []tarEntry, packed bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	var gz *gzip.Writer
	var tw *tar.Writer
	if packed {
		gz = gzip.NewWriter(&buf)
		tw = tar.NewWriter(gz)
	} else {
		tw = tar.NewWriter(&buf)
	}
	for _, entry := range entries {
		kind := entry.typeflag
		if kind == 0 {
			kind = tar.TypeReg
		}
		if err := tw.WriteHeader(&tar.Header{
			Name: entry.name, Mode: 0o600, Size: int64(len(entry.body)), Typeflag: kind,
		}); err != nil {
			t.Fatal(err)
		}
		if len(entry.body) > 0 {
			if _, err := tw.Write(entry.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if gz != nil {
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return buf.Bytes()
}

// Batch symbol uploads store many source maps in one request, invalidate cached maps on replacement,
// and reject malformed archives atomically without leaving temporary files behind.
func TestSourceMapBatch(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	ci := s.newKey("release workflow", "upload")
	reader := s.newKey("laptop", "issues")
	sources := []string{"src/app.ts"}

	// Upload 25 source maps in one build command and confirm all are stored and resolvable.
	const count = 25
	args := []string{"build", "batch-1", "--platform", "web", "--version", "2.0.0"}
	for i := range count {
		file := writeSourceMap(t, "chunk-"+itoa(int64(i))+".js.map", sources, nil, nil, []mapping{
			{line: 0, column: 10, source: 0, sourceLine: i + 10, sourceColumn: 2, name: -1},
		})
		args = append(args, file)
	}
	said := s.run(s.as(ci), args...)
	expectContains(t, "first chunk listed", said, "source map of chunk-0.js")
	expectContains(t, "last chunk listed", said, "source map of chunk-24.js")

	stored := read[[]struct{ Name string }](s, "/api/symbols")
	expect(t, "all batch maps stored", len(stored), count)

	// Resolve a frame through chunk-0.js so the resolver caches it, then replace chunk-0.js in a new batch
	// and verify the cache is invalidated.
	s.report(object{"platform": "web", "version": "2.0.0", "build": "batch-1", "errors": []object{{
		"type":  "BatchFirst",
		"stack": "Error\n    at f (https://shop.test/chunk-0.js:1:11)",
	}}})
	firstIssue := read[[]issue](s, "/api/issues?q=BatchFirst")
	expect(t, "first line resolved", firstIssue[0].Top, "src/app.ts:11")

	updatedA := writeSourceMap(t, "chunk-0.js.map", sources, nil, nil, []mapping{
		{line: 0, column: 10, source: 0, sourceLine: 99, sourceColumn: 4, name: -1},
	})
	updatedB := writeSourceMap(t, "chunk-new.js.map", sources, nil, nil, []mapping{
		{line: 0, column: 10, source: 0, sourceLine: 42, sourceColumn: 1, name: -1},
	})
	s.run(s.as(ci), "build", "batch-2", "--platform", "web", "--version", "2.0.1", updatedA, updatedB)
	s.report(object{"platform": "web", "version": "2.0.1", "build": "batch-2", "errors": []object{{
		"type":  "BatchReplaced",
		"stack": "Error\n    at f (https://shop.test/chunk-0.js:1:11)",
	}}})
	replacedIssue := read[[]issue](s, "/api/issues?q=BatchReplaced")
	expect(t, "replaced map used", replacedIssue[0].Top, "src/app.ts:100")

	// Direct HTTP contract checks: auth, plain tar, validation, and atomic rollback.
	validRaw, err := os.ReadFile(updatedB)
	if err != nil {
		t.Fatal(err)
	}
	plainTar := makeTar(t, []tarEntry{{name: "plain.js", body: validRaw}}, false)
	expect(t, "unauthenticated batch refused",
		s.do("", http.MethodPost, "/v1/symbols", http.Header{"Content-Type": {"application/x-tar"}}, plainTar).status,
		http.StatusUnauthorized)
	expect(t, "issues key cannot upload batch",
		s.do(reader, http.MethodPost, "/v1/symbols", http.Header{"Content-Type": {"application/x-tar"}}, plainTar).status,
		http.StatusForbidden)
	expect(t, "uncompressed tar accepted",
		s.do(ci, http.MethodPost, "/v1/symbols", http.Header{"Content-Type": {"application/x-tar"}}, plainTar).status,
		http.StatusNoContent)

	badBatches := []struct {
		name    string
		entries []tarEntry
	}{
		{"empty archive", nil},
		{"bad map rolls back sibling", []tarEntry{
			{name: "rollback-ok.js", body: validRaw}, {name: "bad.js", body: []byte("nope")},
		}},
		{"path traversal name", []tarEntry{
			{name: "rollback-path.js", body: validRaw}, {name: "../evil.js", body: validRaw},
		}},
		{"duplicate name", []tarEntry{{name: "dup.js", body: validRaw}, {name: "dup.js", body: validRaw}}},
		{"directory entry", []tarEntry{{name: "dir", typeflag: tar.TypeDir}}},
	}
	for _, tc := range badBatches {
		body := makeTar(t, tc.entries, true)
		got := s.do(ci, http.MethodPost, "/v1/symbols", http.Header{
			"Content-Type": {"application/x-tar"}, "Content-Encoding": {"gzip"},
		}, body)
		expect(t, tc.name, got.status, http.StatusBadRequest)
	}
	expect(t, "corrupt gzip rejected", s.do(ci, http.MethodPost, "/v1/symbols", http.Header{
		"Content-Type": {"application/x-tar"}, "Content-Encoding": {"gzip"},
	}, []byte("not gzip")).status, http.StatusBadRequest)

	assertNoLeakedBatchFiles(t, s)
}

func assertNoLeakedBatchFiles(t *testing.T, s *server) {
	t.Helper()
	afterBad := read[[]struct{ Name string }](s, "/api/symbols")
	for _, sym := range afterBad {
		if strings.HasPrefix(sym.Name, "rollback-") || sym.Name == "dup.js" {
			t.Fatalf("rejected batch leaked symbol %q", sym.Name)
		}
	}
	dirEntries, err := os.ReadDir(filepath.Join(s.data, "symbols"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range dirEntries {
		if strings.HasPrefix(entry.Name(), ".writing-") {
			t.Fatalf("leftover temporary symbol file %q", entry.Name())
		}
	}
}

// Against an older server without POST /v1/symbols, the CLI falls back to concurrent PUT /v1/symbols/{name}.
func TestSourceMapBatchFallback(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	ci := s.newKey("release workflow", "upload")
	sources := []string{"src/app.ts"}

	target, err := url.Parse(s.url())
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	var batchHits atomic.Int32
	legacy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/symbols" {
			batchHits.Add(1)
			http.Error(w, `{"error":"there is nothing here"}`, http.StatusNotFound)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	defer legacy.Close()

	fallbackA := writeSourceMap(t, "legacy-a.js.map", sources, nil, nil, []mapping{
		{line: 0, column: 5, source: 0, sourceLine: 7, sourceColumn: 1, name: -1},
	})
	fallbackB := writeSourceMap(t, "legacy-b.js.map", sources, nil, nil, []mapping{
		{line: 0, column: 5, source: 0, sourceLine: 8, sourceColumn: 1, name: -1},
	})
	fallbackC := writeSourceMap(t, "legacy-c.js.map", sources, nil, nil, []mapping{
		{line: 0, column: 5, source: 0, sourceLine: 9, sourceColumn: 1, name: -1},
	})
	legacyEnv := []string{"KAPUT_URL=" + legacy.URL, "KAPUT_KEY=" + ci}
	fallbackOut := s.run(legacyEnv, "build", "legacy-1", "--platform", "web", "--version", "2.0.2",
		fallbackA, fallbackB, fallbackC)
	expect(t, "tried batch endpoint once", batchHits.Load(), int32(1))
	expectContains(t, "fallback uploaded a", fallbackOut, "source map of legacy-a.js")
	expectContains(t, "fallback uploaded c", fallbackOut, "source map of legacy-c.js")

	s.report(object{"platform": "web", "version": "2.0.2", "build": "legacy-1", "errors": []object{{
		"type":  "LegacyFallback",
		"stack": "Error\n    at f (https://shop.test/legacy-b.js:1:6)",
	}}})
	legacyIssue := read[[]issue](s, "/api/issues?q=LegacyFallback")
	expect(t, "fallback map resolves", legacyIssue[0].Top, "src/app.ts:9")
}
