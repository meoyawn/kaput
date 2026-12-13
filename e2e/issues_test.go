package e2e_test

import (
	"net/http"
	"strings"
	"testing"
)

const dartStack = `#0      YouTube._playerInfo (package:shop/youtube.dart:%LINE%:15)
<asynchronous suspension>
#1      Player.open (package:shop/player.dart:88:7)
#2      _rootRun (dart:async/zone.dart:1399:13)`

func dart(line string) string { return strings.ReplaceAll(dartStack, "%LINE%", line) }

// Reports of one fault make one issue whatever build they come from; marking it fixed holds until a newer version
// runs into it again.
func TestIssues(t *testing.T) {
	t.Parallel()
	s := newServer(t)

	s.report(object{"platform": "ios", "version": "1.0.0", "system": "iOS 19.2", "errors": []object{
		{
			"type": "SignInRequired", "message": "YouTube wants an account", "place": "player: source failed after 446ms",
			"stack": dart("1279"), "count": 3,
		},
		{"type": "NotAFeed", "place": "rss: feed failed after 171ms"},
	}})
	// The next version moved the line, and it happened elsewhere in the app: still the same fault.
	s.report(object{"platform": "macos", "version": "1.0.1", "errors": []object{
		{"type": "SignInRequired", "place": "stream: fetching failed", "stack": dart("1301"), "handled": false},
	}})
	// No stack: the place tells faults apart, whatever its numbers.
	s.report(object{"platform": "android", "version": "1.0.1", "errors": []object{
		{"type": "NotAFeed", "place": "rss: feed failed after 75ms"},
	}})

	issues := read[[]issue](s, "/api/issues?state=open")
	expect(t, "issues", len(issues), 2)
	signIn := issues[1]
	if issues[0].Type == "SignInRequired" {
		signIn = issues[0]
	}
	expect(t, "times", signIn.Count, 4)
	expect(t, "top frame", signIn.Top, "YouTube._playerInfo (package:shop/youtube.dart:1301)")
	expect(t, "first version", signIn.FirstVersion, "1.0.0")
	expect(t, "last version", signIn.LastVersion, "1.0.1")

	one := read[detail](s, "/api/issues/"+itoa(signIn.ID))
	expect(t, "reports", len(one.Reports), 2)
	expect(t, "newest first", one.Reports[0].Platform, "macos")
	expect(t, "uncaught", one.Reports[0].Handled, false)
	expect(t, "caught unless said", one.Reports[1].Handled, true)
	expect(t, "system", one.Reports[1].System, "iOS 19.2")
	expect(t, "frames", len(one.Reports[0].Frames), 3)
	expect(t, "frame", one.Reports[0].Frames[1],
		frame{Function: "Player.open", File: "package:shop/player.dart", Line: 88, Column: 7})
	expect(t, "platforms", len(one.Platforms), 2)

	expect(t, "ios only", len(read[[]issue](s, "/api/issues?platform=ios")), 2)
	expect(t, "android only", len(read[[]issue](s, "/api/issues?platform=android")), 1)
	expect(t, "search", len(read[[]issue](s, "/api/issues?q=playerInfo")), 1)

	path := "/api/issues/" + itoa(signIn.ID) + "/state"
	expect(t, "fix", s.do(s.owner, http.MethodPost, path, nil, object{"state": "fixed"}).status, http.StatusNoContent)
	expect(t, "fixed in", read[detail](s, "/api/issues/"+itoa(signIn.ID)).FixedIn, "1.0.1")

	// People still on the fixed version and older ones keep running into it.
	again := func(version, line string) {
		s.report(object{"platform": "ios", "version": version, "errors": []object{
			{"type": "SignInRequired", "stack": dart(line)},
		}})
	}
	again("1.0.1", "1301")
	expect(t, "stays fixed", read[detail](s, "/api/issues/"+itoa(signIn.ID)).State, "fixed")
	expect(t, "out of the open ones", len(read[[]issue](s, "/api/issues?state=open")), 1)

	again("1.1.0", "1310")
	expect(t, "a newer version reopens it", read[detail](s, "/api/issues/"+itoa(signIn.ID)).State, "open")

	expect(t, "ignore", s.do(s.owner, http.MethodPost, path, nil, object{"state": "ignored"}).status,
		http.StatusNoContent)
	again("2.0.0", "1")
	expect(t, "stays ignored", read[detail](s, "/api/issues/"+itoa(signIn.ID)).State, "ignored")
}

func TestRefusedReports(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	for what, body := range map[string]object{
		"no platform":      {"errors": []object{{"type": "X"}}},
		"unknown platform": {"platform": "amiga", "errors": []object{{"type": "X"}}},
		"no errors":        {"platform": "ios", "errors": []object{}},
		"no type":          {"platform": "ios", "errors": []object{{"message": "x"}}},
		"unknown kind":     {"platform": "ios", "errors": []object{{"type": "X", "kind": "oops"}}},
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
