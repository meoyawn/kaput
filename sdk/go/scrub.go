package kaput

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	// home finds the home folder in a text, whichever way its separators lean, and whatever the case of its letters.
	home = homePattern()
	// query finds a link's query, which may say what its reader looks at.
	query = regexp.MustCompile(`(\bhttps?://[^\s?"'<>]+)\?[^\s"'<>]*`)
)

func homePattern() *regexp.Regexp {
	directory, err := os.UserHomeDir()
	directory = strings.TrimRight(filepath.ToSlash(directory), "/")
	if err != nil || strings.Count(directory, "/") < 1 || len(directory) < len("/home") {
		return nil
	}
	separator := `[/\\]`
	parts := strings.Split(directory, "/")
	for i, part := range parts {
		parts[i] = regexp.QuoteMeta(part)
	}
	return regexp.MustCompile(`(?i)` + strings.Join(parts, separator) + `\b`)
}

// Scrub keeps a text's first line, with the home folder written as ~ and no link's query: the default of
// [Options.Scrub]. A path under the home folder names the person who runs the program.
func Scrub(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	line = strings.TrimSpace(line)
	if home != nil {
		line = home.ReplaceAllString(line, "~")
	}
	return query.ReplaceAllString(line, "$1?…")
}

// TypeName names an error by its Go type, under whatever fmt.Errorf and errors.Join wrapped it in: fs.PathError for
// fmt.Errorf("save: %w", &fs.PathError{...}). An error made by errors.New or fmt.Errorf is an error.
func TypeName(err error) string {
	for isWrapper(err) {
		next := errors.Unwrap(err)
		var many interface{ Unwrap() []error }
		if next == nil && errors.As(err, &many) {
			if inner := many.Unwrap(); len(inner) > 0 {
				next = inner[0]
			}
		}
		if next == nil {
			break
		}
		err = next
	}
	switch name := strings.TrimPrefix(fmt.Sprintf("%T", err), "*"); name {
	case "errors.errorString", "fmt.wrapError", "fmt.wrapErrors", "errors.joinError":
		return "error"
	default:
		return name
	}
}

// isWrapper says whether err only wraps others with words, as fmt.Errorf and errors.Join do.
func isWrapper(err error) bool {
	switch fmt.Sprintf("%T", err) {
	case "*fmt.wrapError", "*fmt.wrapErrors", "*errors.joinError":
		return true
	default:
		return false
	}
}
