package e2e_test

import (
	"net/http"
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
