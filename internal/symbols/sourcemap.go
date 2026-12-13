package symbols

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

const (
	vlqShift    = 5
	vlqContinue = 1 << vlqShift
	vlqMask     = vlqContinue - 1
	// A segment has a column alone, or a column and a source position, or those and a name.
	fieldsWithSource = 4
	fieldsWithName   = 5
)

// segment says a position in the built file is a position in a source. All count from 0.
type segment struct {
	line, column             int32
	source, sourceLine, name int32
	sourceColumn             int32
}

// sourceMap is a source map (ECMA-426), read, with dart2js's shortened names when it has them.
type sourceMap struct {
	sources, names []string
	// segments are in the built file's order.
	segments []segment
	// global and instance are dart2js's shortened names, and what they stood for.
	global, instance map[string]string
}

func parseSourceMap(raw []byte) (*sourceMap, error) {
	var document struct {
		Version    int      `json:"version"`
		Sources    []string `json:"sources"`
		SourceRoot string   `json:"sourceRoot"`
		Names      []string `json:"names"`
		Mappings   *string  `json:"mappings"`
		Dart       struct {
			Minified struct {
				Global   string `json:"global"`
				Instance string `json:"instance"`
			} `json:"minified_names"`
		} `json:"x_org_dartlang_dart2js"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		return nil, fmt.Errorf("read source map: %w", err)
	}
	if document.Mappings == nil || document.Sources == nil {
		return nil, errors.New("a source map has sources and mappings, and this has not")
	}
	read := &sourceMap{
		sources: document.Sources, names: document.Names,
		global:   shortened(document.Dart.Minified.Global, document.Names),
		instance: shortened(document.Dart.Minified.Instance, document.Names),
	}
	for i, source := range read.sources {
		if document.SourceRoot != "" && !strings.Contains(source, ":") && !strings.HasPrefix(source, "/") {
			read.sources[i] = strings.TrimSuffix(document.SourceRoot, "/") + "/" + source
		}
	}
	if err := read.decode(*document.Mappings); err != nil {
		return nil, err
	}
	return read, nil
}

// decoder reads mappings, where each number continues the one before it in its place.
type decoder struct {
	into                                           *sourceMap
	line, column, source, sourceLine, sourceColumn int32
	name                                           int32
	fields                                         [fieldsWithName]int32
	count                                          int
}

// end closes a segment, when one was open.
func (d *decoder) end() error {
	if d.count == 0 {
		return nil
	}
	d.column += d.fields[0]
	next := segment{line: d.line, column: d.column, source: -1, name: -1}
	if d.count >= fieldsWithSource {
		d.source, d.sourceLine, d.sourceColumn = d.source+d.fields[1], d.sourceLine+d.fields[2],
			d.sourceColumn+d.fields[3]
		if d.source < 0 || int(d.source) >= len(d.into.sources) {
			return fmt.Errorf("a mapping on line %d names source %d of %d", d.line+1, d.source, len(d.into.sources))
		}
		next.source, next.sourceLine, next.sourceColumn = d.source, d.sourceLine, d.sourceColumn
	}
	if d.count == fieldsWithName {
		d.name += d.fields[4]
		next.name = d.name
	}
	d.into.segments = append(d.into.segments, next)
	d.count = 0
	return nil
}

// decode reads the mappings: lines apart by ";", segments by ",", each a few base64 VLQ numbers.
func (m *sourceMap) decode(mappings string) error {
	reading := decoder{into: m}
	value, shift := int32(0), 0
	for i := range len(mappings) {
		char := mappings[i]
		if char == ',' || char == ';' {
			if err := reading.end(); err != nil {
				return err
			}
			if char == ';' {
				reading.line, reading.column = reading.line+1, 0
			}
			continue
		}
		digit := strings.IndexByte(vlqDigits, char)
		if digit < 0 || reading.count == fieldsWithName {
			return fmt.Errorf("the mappings are not base64 VLQ at byte %d", i)
		}
		value |= int32(digit&vlqMask) << shift
		shift += vlqShift
		if digit&vlqContinue == 0 {
			reading.fields[reading.count], value, shift = signed(value), 0, 0
			reading.count++
		}
	}
	if err := reading.end(); err != nil {
		return err
	}
	// A build writes them in order; one that did not still reads right.
	if !sort.SliceIsSorted(m.segments, m.before) {
		sort.SliceStable(m.segments, m.before)
	}
	return nil
}

// signed reads a VLQ number's sign from its lowest bit.
func signed(value int32) int32 {
	if value&1 != 0 {
		return -(value >> 1)
	}
	return value >> 1
}

const vlqDigits = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"

func (m *sourceMap) before(i, j int) bool {
	a, b := &m.segments[i], &m.segments[j]
	if a.line != b.line {
		return a.line < b.line
	}
	return a.column < b.column
}

// find is the source position of a position in the built file: the last segment at or before it on its own line.
// A position before every segment of its line is in no source.
func (m *sourceMap) find(line, column int) (file string, sourceLine, sourceColumn int, ok bool) {
	after := sort.Search(len(m.segments), func(i int) bool {
		each := &m.segments[i]
		return int(each.line) > line || (int(each.line) == line && int(each.column) > column)
	})
	if after == 0 {
		return "", 0, 0, false
	}
	found := &m.segments[after-1]
	if int(found.line) != line || found.source < 0 {
		return "", 0, 0, false
	}
	return m.sources[found.source], int(found.sourceLine), int(found.sourceColumn), true
}

// shortened reads dart2js's "short,index,short,index" list, each index one of the map's names.
func shortened(list string, names []string) map[string]string {
	long := map[string]string{}
	parts := strings.Split(list, ",")
	for i := 0; i+1 < len(parts); i += 2 {
		var index int
		if _, err := fmt.Sscanf(parts[i+1], "%d", &index); err == nil && index >= 0 && index < len(names) {
			long[parts[i]] = names[index]
		}
	}
	return long
}
