package e2e_test

import (
	"bufio"
	"net/http"
	"strings"
	"testing"
)

// The owner key signs in to the dashboard and nothing else. A program holds a key of its own: CI's only uploads,
// a person's command line only reads and sorts.
func TestKeys(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	ci, cli := s.newKey("release workflow", "upload"), s.newKey("laptop", "issues")
	build := object{"platform": "web"}

	expect(t, "nobody reads", s.do("", http.MethodGet, "/api/issues", nil, nil).status, http.StatusUnauthorized)
	expect(t, "a made-up key", s.do("kaput_issues_x", http.MethodGet, "/api/issues", nil, nil).status,
		http.StatusUnauthorized)
	expect(t, "CI can't read", s.do(ci, http.MethodGet, "/api/issues", nil, nil).status, http.StatusForbidden)
	expect(t, "CI uploads", s.do(ci, http.MethodPut, "/v1/builds/b1", nil, build).status, http.StatusNoContent)
	// Valid upload keys can upload many source maps in a single deploy without hitting the key-guessing limit.
	for i := range 35 {
		expect(t, "bulk build upload",
			s.do(ci, http.MethodPut, "/v1/builds/bulk-"+itoa(int64(i)), nil, build).status, http.StatusNoContent)
	}
	expect(t, "a reader can't upload", s.do(cli, http.MethodPut, "/v1/builds/b2", nil, build).status,
		http.StatusForbidden)
	expect(t, "nobody uploads", s.do("", http.MethodPut, "/v1/builds/b2", nil, build).status, http.StatusUnauthorized)
	expect(t, "a reader reads", s.do(cli, http.MethodGet, "/api/issues", nil, nil).status, http.StatusOK)
	expect(t, "a key makes no keys", s.do(cli, http.MethodPost, "/api/keys", nil,
		object{"name": "more", "scope": "issues"}).status, http.StatusUnauthorized)
	expect(t, "a key lists no keys", s.do(cli, http.MethodGet, "/api/keys", nil, nil).status, http.StatusUnauthorized)

	// The owner key is no key for programs.
	owner := s.run(nil, "owner", "--data", s.data)
	expect(t, "the owner key reads nothing", s.do(owner, http.MethodGet, "/api/issues", nil, nil).status,
		http.StatusUnauthorized)
	expect(t, "a new owner key signs browsers out", s.do(s.owner, http.MethodGet, "/api/issues", nil, nil).status,
		http.StatusUnauthorized)
	expect(t, "a wrong owner key", s.do("", http.MethodPost, "/api/sign-in", nil, object{"key": "kaput_owner_no"}).status,
		http.StatusUnauthorized)
	signedIn := s.do("", http.MethodPost, "/api/sign-in", nil, object{"key": owner})
	s.owner = strings.Split(signedIn.header.Get("Set-Cookie"), ";")[0]

	// Another site's page can't use the dashboard's cookie.
	expect(t, "another site", s.do(s.owner, http.MethodPost, "/api/keys", http.Header{
		"Origin": {"https://evil.test"}, "Sec-Fetch-Site": {"cross-site"},
	}, object{"name": "x", "scope": "issues"}).status, http.StatusForbidden)

	keys := read[[]struct {
		ID     int64
		Name   string
		Scope  string
		Used   *string
		Secret string
	}](s, "/api/keys")
	expect(t, "keys", len(keys), 2)
	expect(t, "newest first", keys[0].Name, "laptop")
	expect(t, "no secret after it was made", keys[0].Secret, "")
	if keys[0].Used == nil {
		t.Fatal("the day a key worked was not noted")
	}
	expect(t, "revoke", s.do(s.owner, http.MethodDelete, "/api/keys/"+itoa(keys[0].ID), nil, nil).status,
		http.StatusNoContent)
	expect(t, "revoked", s.do(cli, http.MethodGet, "/api/issues", nil, nil).status, http.StatusUnauthorized)
}

// `kaput login` prints a link; the owner approves it in the dashboard, and the command line is in.
func TestCommandLine(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	s.report(object{"platform": "ios", "version": "1.0.0", "system": "iOS 19.2", "errors": []object{{
		"type": "PaymentDeclined", "message": "Card issuer refused authorization", "place": "checkout: paying",
		"stack": dart("1279"), "handled": false,
	}}})

	login := s.command(nil, "login", s.url())
	printed, err := login.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := login.Start(); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(printed)
	var code, id string
	for lines.Scan() {
		line := strings.TrimSpace(lines.Text())
		if _, after, ok := strings.Cut(line, "approve code "); ok {
			code = strings.TrimSuffix(after, ":")
		}
		if _, after, ok := strings.Cut(line, "http://kaput.test/login/"); ok {
			id = after
			break
		}
	}
	if code == "" || id == "" {
		t.Fatalf("login printed no code or link: %q %q", code, id)
	}
	expect(t, "only the owner sees it", s.do("", http.MethodGet, "/api/logins/"+id, nil, nil).status,
		http.StatusUnauthorized)
	asked := read[struct{ Code, Name, Secret string }](s, "/api/logins/"+id)
	expect(t, "the page shows the same code", asked.Code, code)
	expect(t, "the page has no secret", asked.Secret, "")
	expect(t, "approve", s.do(s.owner, http.MethodPost, "/api/logins/"+id+"/approve", nil, nil).status,
		http.StatusNoContent)
	for lines.Scan() {
	}
	if err := login.Wait(); err != nil {
		t.Fatal(err)
	}
	expect(t, "asked once", s.do(s.owner, http.MethodPost, "/api/logins/"+id+"/approve", nil, nil).status,
		http.StatusNotFound)

	listed := s.run(nil, "issues")
	expectContains(t, "issues", listed, "PaymentDeclined: Card issuer refused authorization")
	expectContains(t, "issues", listed, "Payments._charge (package:shop/payments.dart:1279)")
	shown := s.run(nil, "show", "1")
	expectContains(t, "show", shown, "#1  PaymentDeclined: Card issuer refused authorization  (open)")
	expectContains(t, "show", shown, "ios, iOS 19.2, 1.0.0, uncaught")
	expectContains(t, "show", shown, "Checkout.submit  package:shop/checkout.dart:88")
	expectContains(t, "fix", s.run(nil, "fix", "1"), "#1 is fixed")
	expectContains(t, "nothing open", s.run(nil, "issues"), "No issues.")
	expectContains(t, "fixed ones", s.run(nil, "issues", "--state", "fixed", "--json"), `"fixedIn":"1.0.0"`)
	expectContains(t, "sql", s.run(nil, "sql", "SELECT type, count FROM issues"), "PaymentDeclined  1")
	if output, err := s.command(nil, "sql", "DELETE FROM issues").CombinedOutput(); err == nil {
		t.Fatalf("SQL wrote: %s", output)
	}
	expect(t, "nothing deleted", len(read[[]issue](s, "/api/issues")), 1)

	s.run(nil, "logout")
	if output, err := s.command(nil, "issues").CombinedOutput(); err == nil {
		t.Fatalf("signed out, and still read: %s", output)
	}
	expect(t, "its key is gone", len(read[[]object](s, "/api/keys")), 0)
}
