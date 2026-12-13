package e2e_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

func itoa(id int64) string { return strconv.FormatInt(id, 10) }

// mapping says a position in a built file is a position in a source. Lines and columns count from 0, as in a
// source map; name is an index into the map's names, or -1.
type mapping struct{ line, column, source, sourceLine, sourceColumn, name int }

const vlqDigits = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"

func vlq(value int) string {
	value <<= 1
	if value < 0 {
		value = -value | 1
	}
	out := ""
	for {
		digit := value & 31
		value >>= 5
		if value > 0 {
			digit |= 32
		}
		out += string(vlqDigits[digit])
		if value == 0 {
			return out
		}
	}
}

// writeSourceMap writes a source map as a build would, and returns its path.
func writeSourceMap(t *testing.T, name string, sources, names []string, extra object, mappings []mapping) string {
	t.Helper()
	sort.Slice(mappings, func(i, j int) bool {
		if mappings[i].line != mappings[j].line {
			return mappings[i].line < mappings[j].line
		}
		return mappings[i].column < mappings[j].column
	})
	var text strings.Builder
	var line, column, source, sourceLine, sourceColumn, named int
	for _, each := range mappings {
		if each.line > line {
			text.WriteString(strings.Repeat(";", each.line-line))
			line, column = each.line, 0
		} else if text.Len() > 0 && !strings.HasSuffix(text.String(), ";") {
			text.WriteString(",")
		}
		text.WriteString(vlq(each.column-column) + vlq(each.source-source) + vlq(each.sourceLine-sourceLine) +
			vlq(each.sourceColumn-sourceColumn))
		column, source, sourceLine, sourceColumn = each.column, each.source, each.sourceLine, each.sourceColumn
		if each.name >= 0 {
			text.WriteString(vlq(each.name - named))
			named = each.name
		}
	}
	document := object{"version": 3, "sources": sources, "names": names, "mappings": text.String()}
	maps.Copy(document, extra)
	raw, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
