// Package symbols makes the frames of built files readable with the source maps a build's CI uploaded.
package symbols

import (
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"strings"
	"sync"

	"github.com/meoyawn/kaput/internal/stack"
)

// kept is how many read maps stay in memory: a web build has two, its WebAssembly and its JavaScript.
const kept = 4

// minifiedType is how dart2js prints a type whose name it shortened.
const minifiedType = "minified:"

// Files finds an uploaded source map by the name of the file it describes.
type Files interface {
	// SourceMap returns [fs.ErrNotExist] when there is no map for the name.
	SourceMap(name string) ([]byte, error)
}

// table is one build file's source map, read.
type table struct {
	*sourceMap

	name string
}

// Resolver turns positions in built files into positions in their sources.
type Resolver struct {
	files Files

	mu     sync.Mutex
	tables []*table
	// absent remembers the names with no map, until one is uploaded.
	absent map[string]bool
}

// NewResolver reads maps from files as frames need them.
func NewResolver(files Files) *Resolver { return &Resolver{files: files, absent: map[string]bool{}} }

// Forget drops what is known of each name, when its map is uploaded or replaced.
func (r *Resolver) Forget(names ...string) {
	if len(names) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	drop := make(map[string]bool, len(names))
	for _, name := range names {
		delete(r.absent, name)
		drop[name] = true
	}
	keptTables := r.tables[:0]
	for _, each := range r.tables {
		if !drop[each.name] {
			keptTables = append(keptTables, each)
		}
	}
	clear(r.tables[len(keptTables):])
	r.tables = keptTables
}

// Resolve makes frames readable in place, and returns the type's name as the source has it.
//
// One map is read at a time: a web build's is tens of megabytes.
func (r *Resolver) Resolve(errorType string, frames []stack.Frame) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var all error
	for i := range frames {
		frame := &frames[i]
		if !frame.Built {
			continue
		}
		found, err := r.table(frame.Module())
		if err != nil {
			all = errors.Join(all, err)
		}
		if found == nil {
			continue
		}
		found.resolve(frame)
		if short, ok := strings.CutPrefix(errorType, minifiedType); ok {
			if long, ok := found.global[short]; ok {
				errorType = long
			}
		}
	}
	return errorType, all
}

func (r *Resolver) table(name string) (*table, error) {
	if r.absent[name] {
		return nil, nil
	}
	for i, each := range r.tables {
		if each.name == name {
			// The one just used is dropped last.
			r.tables = append(append(r.tables[:i:i], r.tables[i+1:]...), each)
			return each, nil
		}
	}
	raw, err := r.files.SourceMap(name)
	if errors.Is(err, fs.ErrNotExist) {
		r.absent[name] = true
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read source map of %q: %w", name, err)
	}
	read, err := newTable(name, raw)
	if err != nil {
		r.absent[name] = true
		return nil, err
	}
	if len(r.tables) == kept {
		r.tables = r.tables[1:]
	}
	r.tables = append(r.tables, read)
	return read, nil
}

// Check says whether bytes are a source map kaput can read.
func Check(raw []byte) error {
	_, err := newTable("upload", raw)
	return err
}

func newTable(name string, raw []byte) (*table, error) {
	read, err := parseSourceMap(raw)
	if err != nil {
		return nil, fmt.Errorf("source map of %q: %w", name, err)
	}
	return &table{read, name}, nil
}

// lastName is the last identifier of a JavaScript frame's function, such as yK in "b15/$async$yK<".
var lastName = regexp.MustCompile(`[A-Za-z_$][\w$]*`)

func (t *table) resolve(frame *stack.Frame) {
	// A WebAssembly map has one line, and the address in the module for a column.
	line, column := 0, frame.Offset
	if !frame.Wasm {
		line, column = frame.Line-1, max(frame.Column-1, 0)
	}
	source, sourceLine, sourceColumn, ok := t.find(line, column)
	if !ok {
		return
	}
	frame.File, frame.Line, frame.Column, frame.Resolved = source, sourceLine+1, sourceColumn+1, true
	if frame.Wasm {
		// The module's own name section already says the function.
		return
	}
	names := lastName.FindAllString(frame.Function, -1)
	if len(names) == 0 {
		return
	}
	short := strings.TrimPrefix(names[len(names)-1], "$async$")
	if long, ok := t.instance[short]; ok {
		frame.Function = long
	} else if long, ok := t.global[short]; ok {
		frame.Function = long
	} else {
		// A shortened name says nothing next to the source's own line.
		frame.Function = ""
	}
}
