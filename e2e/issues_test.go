package e2e_test

import (
	"net/http"
	"strings"
	"testing"
)

const dartStack = `#0      Payments._charge (package:shop/payments.dart:%LINE%:15)
<asynchronous suspension>
#1      Checkout.submit (package:shop/checkout.dart:88:7)
#2      _rootRun (dart:async/zone.dart:1399:13)`

func dart(line string) string { return strings.ReplaceAll(dartStack, "%LINE%", line) }

// Reports of one fault make one issue whatever build they come from; marking it fixed holds until a newer version
// runs into it again.
func TestIssues(t *testing.T) {
	t.Parallel()
	s := newServer(t)

	s.report(object{"platform": "ios", "version": "1.0.0", "system": "iOS 19.2", "errors": []object{
		{
			"type": "PaymentDeclined", "message": "Card issuer refused authorization",
			"place": "checkout: paying failed after 446ms", "stack": dart("1279"), "count": 3,
		},
		{"type": "InvalidCoupon", "place": "cart: coupon failed after 171ms"},
	}})
	// The next version moved the line, and it happened elsewhere in the app: still the same fault.
	s.report(object{"platform": "macos", "version": "1.0.1", "errors": []object{
		{"type": "PaymentDeclined", "place": "checkout: retry failed", "stack": dart("1301"), "handled": false},
	}})
	// No stack: the place tells faults apart, whatever its numbers or duration units.
	s.report(object{"platform": "android", "version": "1.0.1", "errors": []object{
		{"type": "InvalidCoupon", "place": "cart: coupon failed after 3.7s"},
	}})

	issues := read[[]issue](s, "/api/issues?state=open")
	expect(t, "issues", len(issues), 2)
	declined := issues[1]
	if issues[0].Type == "PaymentDeclined" {
		declined = issues[0]
	}
	expect(t, "times", declined.Count, 4)
	expect(t, "top frame", declined.Top, "Payments._charge (package:shop/payments.dart:1301)")
	expect(t, "first version", declined.FirstVersion, "1.0.0")
	expect(t, "last version", declined.LastVersion, "1.0.1")

	one := read[detail](s, "/api/issues/"+itoa(declined.ID))
	expect(t, "reports", len(one.Reports), 2)
	expect(t, "newest first", one.Reports[0].Platform, "macos")
	expect(t, "uncaught", one.Reports[0].Handled, false)
	expect(t, "caught unless said", one.Reports[1].Handled, true)
	expect(t, "system", one.Reports[1].System, "iOS 19.2")
	expect(t, "frames", len(one.Reports[0].Frames), 3)
	expect(t, "frame", one.Reports[0].Frames[1],
		frame{Function: "Checkout.submit", File: "package:shop/checkout.dart", Line: 88, Column: 7})
	expect(t, "platforms", len(one.Platforms), 2)

	expect(t, "ios only", len(read[[]issue](s, "/api/issues?platform=ios")), 2)
	expect(t, "android only", len(read[[]issue](s, "/api/issues?platform=android")), 1)
	expect(t, "search", len(read[[]issue](s, "/api/issues?q=charge")), 1)

	path := "/api/issues/" + itoa(declined.ID) + "/state"
	expect(t, "fix", s.do(s.owner, http.MethodPost, path, nil, object{"state": "fixed"}).status, http.StatusNoContent)
	expect(t, "fixed in", read[detail](s, "/api/issues/"+itoa(declined.ID)).FixedIn, "1.0.1")

	// People still on the fixed version and older ones keep running into it.
	again := func(version, line string) {
		s.report(object{"platform": "ios", "version": version, "errors": []object{
			{"type": "PaymentDeclined", "stack": dart(line)},
		}})
	}
	again("1.0.1", "1301")
	expect(t, "stays fixed", read[detail](s, "/api/issues/"+itoa(declined.ID)).State, "fixed")
	expect(t, "out of the open ones", len(read[[]issue](s, "/api/issues?state=open")), 1)

	again("1.1.0", "1310")
	expect(t, "a newer version reopens it", read[detail](s, "/api/issues/"+itoa(declined.ID)).State, "open")

	expect(t, "ignore", s.do(s.owner, http.MethodPost, path, nil, object{"state": "ignored"}).status,
		http.StatusNoContent)
	again("2.0.0", "1")
	expect(t, "stays ignored", read[detail](s, "/api/issues/"+itoa(declined.ID)).State, "ignored")
}

// Closing an issue for a lagging install base (such as mobile clients) uses the newest
// version known across builds and issues, ignores lagging/unversioned reports, and still reopens
// when a newer patch or release hits the fault.
func TestFixedLaggingInstalls(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	ci := s.newKey("release workflow", "upload")
	cli := s.newKey("triage", "issues")

	// CI has already shipped 0.3.6 even though this issue was only reported on 0.3.0.
	s.run(s.as(ci), "build", "web-036", "--platform", "web", "--version", "0.3.6", "--revision", "abc036")
	s.report(object{"platform": "web", "version": "0.3.0", "errors": []object{
		{"type": "GatewayTimeout", "place": "payments: gateway failed", "stack": dart("42")},
	}})
	// A newer version reports, then an older lagging Android install reports after it:
	// lastVersion must stay monotonic and not downgrade to 0.3.3.
	s.report(object{"platform": "ios", "version": "0.3.5", "errors": []object{
		{"type": "GatewayTimeout", "place": "payments: gateway failed", "stack": dart("42")},
	}})
	s.report(object{"platform": "android", "version": "0.3.3", "errors": []object{
		{"type": "GatewayTimeout", "place": "payments: gateway failed", "stack": dart("42")},
	}})
	expect(t, "monotonic last version", read[detail](s, "/api/issues/1").LastVersion, "0.3.5")

	// Marking fixed uses the newest known version across the whole project (0.3.6), not 0.3.5.
	expectContains(t, "fix", s.run(s.as(cli), "fix", "1"), "#1 is fixed")
	expect(t, "fixed cutoff", read[detail](s, "/api/issues/1").FixedIn, "0.3.6")

	// Lagging installs on 0.3.3, 0.3.5, 0.3.6, or an unversioned startup report do not reopen it.
	for _, report := range []object{
		{"platform": "android", "version": "0.3.3"},
		{"platform": "ios", "version": "0.3.5"},
		{"platform": "ios", "version": "0.3.6"},
		{"platform": "ios", "version": ""},
	} {
		report["errors"] = []object{{"type": "GatewayTimeout", "stack": dart("42")}}
		s.report(report)
		expect(t, "stays fixed", read[detail](s, "/api/issues/1").State, "fixed")
	}

	// A patch over 0.3.6 is newer than 0.3.6 and reopens the issue.
	s.run(s.as(ci), "build", "ios-0.3.6-patch1", "--platform", "ios", "--version", "0.3.6", "--patch", "1",
		"--revision", "def036p1")
	s.report(object{"platform": "ios", "version": "0.3.6", "build": "ios-0.3.6-patch1", "errors": []object{
		{"type": "GatewayTimeout", "stack": dart("42")},
	}})
	expect(t, "patch reopens", read[detail](s, "/api/issues/1").State, "open")
	expect(t, "patch advances last version", read[detail](s, "/api/issues/1").LastVersion, "0.3.6-patch.1")

	// Marking fixed again remembers 0.3.6-patch.1; unpatched 0.3.6 stays fixed, 0.3.7 reopens.
	s.run(s.as(cli), "fix", "1")
	expect(t, "fixed cutoff with patch", read[detail](s, "/api/issues/1").FixedIn, "0.3.6-patch.1")
	s.report(object{"platform": "android", "version": "0.3.6", "errors": []object{
		{"type": "GatewayTimeout", "stack": dart("42")},
	}})
	expect(t, "unpatched stays fixed", read[detail](s, "/api/issues/1").State, "fixed")
	s.report(object{"platform": "android", "version": "0.3.7", "errors": []object{
		{"type": "GatewayTimeout", "stack": dart("42")},
	}})
	expect(t, "next release reopens", read[detail](s, "/api/issues/1").State, "open")

	// Explicit --version sets the cutoff directly (e.g. before CI finishes registering a build).
	s.run(s.as(cli), "fix", "1", "--version", "0.4.0")
	expect(t, "explicit fixed cutoff", read[detail](s, "/api/issues/1").FixedIn, "0.4.0")
	s.report(object{"platform": "ios", "version": "0.4.0", "errors": []object{
		{"type": "GatewayTimeout", "stack": dart("42")},
	}})
	expect(t, "at explicit cutoff stays fixed", read[detail](s, "/api/issues/1").State, "fixed")
	s.report(object{"platform": "ios", "version": "0.4.1", "errors": []object{
		{"type": "GatewayTimeout", "stack": dart("42")},
	}})
	expect(t, "above explicit cutoff reopens", read[detail](s, "/api/issues/1").State, "open")
}

// Each source keeps its own version timeline: a backend or website deploy with date-based versions
// does not raise the fixedIn cutoff of an app issue (or vice versa).
func TestFixedPerSourceIsolation(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	ci := s.newKey("deploy", "upload")
	cli := s.newKey("triage", "issues")

	s.run(s.as(ci), "build", "app-036", "--source", "app", "--platform", "web", "--version", "0.3.6",
		"--revision", "aaa036")
	s.run(s.as(ci), "build", "backend-20261213", "--source", "backend", "--platform", "linux",
		"--version", "2026.12.13.1900", "--revision", "bbb1900")
	expectContains(t, "builds list includes source", s.run(s.as(cli), "builds"), "backend")

	s.report(object{"source": "app", "platform": "ios", "version": "0.3.5", "errors": []object{
		{"type": "PaymentDeclined", "stack": dart("42")},
	}})
	s.report(object{"source": "backend", "platform": "linux", "version": "2026.12.13.1800", "errors": []object{
		{"type": "DatabaseError", "place": "POST /sync"},
	}})

	// Fixing the app issue uses app's newest version (0.3.6), ignoring backend's 2026.12.13.1900.
	s.run(s.as(cli), "fix", "1")
	expect(t, "app fixed cutoff", read[detail](s, "/api/issues/1").FixedIn, "0.3.6")
	s.report(object{"source": "app", "platform": "ios", "version": "0.3.7", "errors": []object{
		{"type": "PaymentDeclined", "stack": dart("42")},
	}})
	expect(t, "newer app version reopens", read[detail](s, "/api/issues/1").State, "open")

	// Fixing the backend issue uses backend's newest build version (2026.12.13.1900).
	s.run(s.as(cli), "fix", "2")
	expect(t, "backend fixed cutoff", read[detail](s, "/api/issues/2").FixedIn, "2026.12.13.1900")
	s.report(object{"source": "backend", "platform": "linux", "version": "2026.12.13.1900", "errors": []object{
		{"type": "DatabaseError", "place": "POST /sync"},
	}})
	expect(t, "same backend version stays fixed", read[detail](s, "/api/issues/2").State, "fixed")
	s.report(object{"source": "backend", "platform": "linux", "version": "2026.12.13.1901", "errors": []object{
		{"type": "DatabaseError", "place": "POST /sync"},
	}})
	expect(t, "newer backend version reopens", read[detail](s, "/api/issues/2").State, "open")
}

func TestRefusedReports(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	for what, body := range map[string]object{
		"no platform":      {"errors": []object{{"type": "X"}}},
		"unknown platform": {"platform": "amiga", "errors": []object{{"type": "X"}}},
		"no errors":        {"platform": "ios", "errors": []object{}},
		"no type":          {"platform": "ios", "errors": []object{{"message": "x"}}},
		"unknown kind":     {"platform": "ios", "errors": []object{{"type": "X", "kind": "bogus"}}},
		"unknown field":    {"platform": "ios", "install": "i1", "errors": []object{{"type": "X"}}},
	} {
		expect(t, what, s.do("", http.MethodPost, "/v1/reports", nil, body).status, http.StatusBadRequest)
	}
	expect(t, "nothing kept", len(read[[]issue](s, "/api/issues")), 0)

	// A page on another origin asks first, then reads the answer.
	asked := s.do("", http.MethodOptions, "/v1/reports", http.Header{
		"Origin": {"https://shop.test"}, "Access-Control-Request-Method": {"POST"},
	}, nil)
	expect(t, "preflight", asked.status, http.StatusNoContent)
	expect(t, "any page", asked.header.Get("Access-Control-Allow-Origin"), "*")
	expect(t, "json", asked.header.Get("Access-Control-Allow-Headers"), "Content-Type")
}
