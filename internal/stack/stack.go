// Package stack reads the stack traces Dart, browsers and Go print, and tells one fault from another.
package stack

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	// maxFrames is how much of a stack is kept.
	maxFrames = 64
	// fingerprintFrames is how many frames tell one fault from another: where it was thrown, whoever asked.
	fingerprintFrames = 1
	hexBase           = 16
)

// Frame is one line of a stack.
type Frame struct {
	Function string `json:"function"`
	// File is where the code is, as the stack or the symbols name it.
	File string `json:"file"`
	// Line and Column count from 1, and are 0 when unknown.
	Line   int `json:"line"`
	Column int `json:"column"`
	// Offset is the address in a WebAssembly module, when the frame is in one.
	Offset int `json:"offset,omitempty"`
	// Wasm says the frame is in a WebAssembly module.
	Wasm bool `json:"wasm,omitempty"`
	// Resolved says symbols turned a built file's position into the source's.
	Resolved bool `json:"resolved,omitempty"`
	// Built says the frame is in a file a build made, which only symbols make readable.
	Built bool `json:"built,omitempty"`
	// Library says the frame is in the language's, the framework's or a package's code; [Classify] sets it.
	Library bool `json:"library,omitempty"`
	// Own says the frame is under one of its build's roots, and File is its path in the repository.
	Own bool `json:"own,omitempty"`
}

// Module is the name symbols for the frame's file are kept under: its last path segment.
func (f *Frame) Module() string {
	file := f.File
	if cut := strings.IndexAny(file, "?#"); cut >= 0 {
		file = file[:cut]
	}
	return path.Base(file)
}

// Readable says whether the frame names source code, not a position in a build's output.
func (f *Frame) Readable() bool { return f.Resolved || (!f.Built && f.File != "") }

// Classify marks the frames in the language's or the framework's own code, once their files are the sources'.
func Classify(frames []Frame, roots map[string]string) {
	prefixes := slices.SortedFunc(maps.Keys(roots), func(a, b string) int { return len(b) - len(a) })
	for i := range frames {
		frame := &frames[i]
		if !frame.Readable() {
			continue
		}
		at := slices.IndexFunc(prefixes, func(prefix string) bool { return strings.HasPrefix(frame.File, prefix) })
		if at >= 0 {
			frame.File, frame.Own = roots[prefixes[at]]+strings.TrimPrefix(frame.File, prefixes[at]), true

			continue
		}
		// A build that says where its own code is has no other.
		frame.Library = len(roots) > 0 || frame.inLibrary()
	}
}

func (f *Frame) inLibrary() bool {
	if strings.HasSuffix(f.File, ".go") || strings.HasSuffix(f.File, ".s") {
		return f.inGoLibrary()
	}
	for _, prefix := range []string{
		"dart:", "org-dartlang-sdk:", "package:flutter/", "package:flutter_", "package:logging/",
		"package:kaput/", "package:stack_trace/", "node:", "bun:",
	} {
		if strings.HasPrefix(f.File, prefix) {
			return true
		}
	}
	return strings.Contains(f.File, "/dart-sdk/lib/") || strings.Contains(f.File, "/packages/flutter/lib/") ||
		strings.Contains(f.File, "/.pub-cache/") || strings.Contains(f.File, "/node_modules/")
}

// inGoLibrary says whether a Go frame is in the standard library, in a module the program depends on (whose files
// keep their version, as in github.com/shop/money@v1.2.0/round.go), or in kaput's SDK. A program's own packages are
// its main package and those whose path starts with a domain.
func (f *Frame) inGoLibrary() bool {
	if strings.Contains(f.File, "@v") {
		return true
	}
	name, _, _ := strings.Cut(f.Function, "[")
	slash := strings.LastIndex(name, "/")
	dot := strings.Index(name[slash+1:], ".")
	if dot < 0 {
		// The runtime's own frames, such as panic.
		return true
	}
	pkg := name[:slash+1+dot]
	if pkg == "github.com/meoyawn/kaput" || strings.HasPrefix(pkg, "github.com/meoyawn/kaput/") {
		return true
	}
	first, _, _ := strings.Cut(pkg, "/")
	return pkg != "main" && !strings.Contains(first, ".")
}

var (
	// #0      Basket.pay (package:shop/basket.dart:88:15).
	dartFrame = regexp.MustCompile(`^#\d+\s+(.*?) \((.+?)\)$`)
	// Where a Go frame is, on the line under its function: a tab, then /src/shop/basket.go:88 +0x1d.
	goPosition = regexp.MustCompile(`^\t(.+):(\d+)(?: \+0x[0-9a-fA-F]+)?$`)
	// file:line:column or file:line.
	position = regexp.MustCompile(`^(.*?):(\d+)(?::(\d+))?$`)
	// https://host/main.dart.64fe.wasm:wasm-function[1518]:0x17b311.
	wasmPosition = regexp.MustCompile(`^(.*):wasm-function\[\d+\]:0x([0-9a-fA-F]+)$`)
)

// Parse reads the frames of a stack as text: Dart's, V8's, Firefox's, Safari's or Go's.
func Parse(text string) []Frame {
	if frames := parseGo(text); len(frames) > 0 {
		return frames
	}
	frames := []Frame{}
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		frame, ok := parseLine(line)
		if !ok {
			continue
		}
		frames = append(frames, frame)
		if len(frames) == maxFrames {
			break
		}
	}
	return frames
}

// parseGo reads a stack as Go prints it: each frame's function, and under it, after a tab, its file and line. Frames
// above a panic are those of whoever recovered it, so the frames start under it, where the program panicked.
func parseGo(text string) []Frame {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	frames := []Frame{}
	for i := 0; i+1 < len(lines); i++ {
		found := goPosition.FindStringSubmatch(lines[i+1])
		if found == nil || lines[i] == "" || strings.HasPrefix(lines[i], "\t") {
			continue
		}
		function, ok := goFunction(lines[i])
		if !ok {
			continue
		}
		i++
		if function == "panic" || function == "runtime.gopanic" {
			frames = frames[:0]
			continue
		}
		line, _ := strconv.Atoi(found[2])
		frames = append(frames, Frame{Function: function, File: found[1], Line: line})
	}
	return frames[:min(len(frames), maxFrames)]
}

// goFunction is a Go frame's function without its arguments: main.(*Basket).pay of "main.(*Basket).pay(0xc000010000)",
// and main.main of the statement that started a goroutine, "created by main.main in goroutine 1".
func goFunction(line string) (string, bool) {
	if started, ok := strings.CutPrefix(line, "created by "); ok {
		function, _, _ := strings.Cut(started, " in goroutine ")
		return function, function != ""
	}
	open := strings.LastIndex(line, "(")
	if open <= 0 || !strings.HasSuffix(line, ")") {
		return "", false
	}
	return line[:open], true
}

func parseLine(line string) (Frame, bool) {
	if found := dartFrame.FindStringSubmatch(line); found != nil {
		return locate(found[1], found[2]), true
	}
	if rest, ok := strings.CutPrefix(line, "at "); ok {
		// V8: "at function (location)" or "at location".
		if open := strings.LastIndex(rest, " ("); open >= 0 && strings.HasSuffix(rest, ")") {
			return locate(strings.TrimPrefix(rest[:open], "async "), rest[open+2:len(rest)-1]), true
		}
		return locate("", rest), true
	}
	// Firefox and Safari: "function@location", and "@location" for code with no name.
	if at := strings.LastIndex(line, "@"); at >= 0 && strings.Contains(line[at:], ":") {
		return locate(line[:at], line[at+1:]), true
	}
	return Frame{}, false
}

func locate(function, location string) Frame {
	frame := Frame{Function: function, File: location}
	if found := wasmPosition.FindStringSubmatch(location); found != nil {
		offset, _ := strconv.ParseInt(found[2], hexBase, 64)
		frame.File, frame.Offset, frame.Wasm, frame.Built = found[1], int(offset), true, true
		return frame
	}
	if found := position.FindStringSubmatch(location); found != nil {
		frame.File = found[1]
		frame.Line, _ = strconv.Atoi(found[2])
		frame.Column, _ = strconv.Atoi(found[3])
	}
	frame.Built = strings.HasPrefix(frame.File, "http://") || strings.HasPrefix(frame.File, "https://")
	return frame
}

// Top is the first frame worth reading: the first readable one outside libraries, else the first readable one.
func Top(frames []Frame) *Frame {
	var first *Frame
	for i := range frames {
		if !frames[i].Readable() {
			continue
		}
		if !frames[i].Library {
			return &frames[i]
		}
		if first == nil {
			first = &frames[i]
		}
	}
	return first
}

var (
	duration = regexp.MustCompile(`\d+(?:\.\d+)?(?:ns|us|µs|ms|s)\b`)
	digits   = regexp.MustCompile(`\d+(?:\.\d+)?`)
)

// canonicalFunction drops runtime-specific prefixes and suffixes (such as dart2wasm's "M." prefix
// and " inner" / " (body)" async suffixes) so the same fault across native and web shares one issue.
func canonicalFunction(name string) string {
	name = strings.TrimPrefix(name, "M.")
	name = strings.TrimSuffix(name, " inner")
	name = strings.TrimSuffix(name, " (body)")
	return name
}

// Fingerprint is what reports of one fault share.
//
// Faults are told apart by their kind, their type and the first readable frame outside libraries, without its line
// number, so a fault keeps its issue from one build to the next and whatever called into it. A stack that says
// nothing readable leaves the place the sender named, or else the message, with every number and duration taken out.
func Fingerprint(kind, errorType, place, message string, frames []Frame) string {
	parts := []string{kind, errorType}
	always := len(parts)
	for i := range frames {
		if frames[i].Readable() && !frames[i].Library {
			parts = append(parts, canonicalFunction(frames[i].Function)+"|"+frames[i].File)
		}
		if len(parts) == always+fingerprintFrames {
			break
		}
	}
	if len(parts) == always {
		said := place
		if said == "" {
			said = message
		}
		said = duration.ReplaceAllString(said, "0")
		parts = append(parts, digits.ReplaceAllString(said, "0"))
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return hex.EncodeToString(sum[:16])
}
