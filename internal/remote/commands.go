package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
)

const (
	pollEvery = 2 * time.Second
	// shownReports is how many of an issue's latest reports are listed under its stack.
	shownReports = 5
	messageWidth = 70
	columnGap    = 2
)

// Login asks the server to let this command line in, waits for the owner to say yes in a browser, and keeps the key.
//
// It prints the link and the code the page must show, and calls open with the link when there is a browser to try.
func Login(ctx context.Context, origin, name string, output io.Writer, open func(link string)) error {
	client, err := NewClient(origin, "")
	if err != nil {
		return err
	}
	var login struct {
		Secret string `json:"secret"`
		Code   string `json:"code"`
		Link   string `json:"link"`
	}
	if err := client.send(ctx, http.MethodPost, "/api/logins", map[string]string{"name": name}, &login); err != nil {
		return err
	}
	fmt.Fprintf(output, "Open this in a browser signed in to kaput, and approve code %s:\n\n  %s\n\n",
		login.Code, login.Link)
	open(login.Link)
	client.key = login.Secret
	ticker := time.NewTicker(pollEvery)
	defer ticker.Stop()
	for {
		var answer struct {
			State string `json:"state"`
		}
		if err := client.get(ctx, "/api/logins/mine", nil, &answer); err != nil {
			return err
		}
		switch answer.State {
		case "approved":
			if err := (&Settings{URL: client.base.String(), Key: login.Secret}).Save(); err != nil {
				return err
			}
			_, err := fmt.Fprintln(output, "Signed in.")
			return err
		case "gone":
			return errors.New("the request was refused, or ten minutes passed")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// Logout revokes this command line's key and forgets it.
func (c *Client) Logout(ctx context.Context) error {
	err := c.call(ctx, http.MethodDelete, "/api/keys/mine", nil, nil, nil)
	// A key the owner already revoked is as gone.
	if known := (*refused)(nil); err != nil && !errors.As(err, &known) {
		return err
	}
	return Forget()
}

type issue struct {
	ID           int64     `json:"id"`
	Kind         string    `json:"kind"`
	Type         string    `json:"type"`
	Message      string    `json:"message"`
	Place        string    `json:"place"`
	Top          string    `json:"top"`
	State        string    `json:"state"`
	FixedIn      string    `json:"fixedIn"`
	FirstSeen    time.Time `json:"firstSeen"`
	LastSeen     time.Time `json:"lastSeen"`
	FirstVersion string    `json:"firstVersion"`
	LastVersion  string    `json:"lastVersion"`
	Count        int       `json:"count"`
}

type tally struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

type frame struct {
	Function string `json:"function"`
	File     string `json:"file"`
	Line     int    `json:"line"`
	Built    bool   `json:"built"`
	Resolved bool   `json:"resolved"`
}

type report struct {
	Received time.Time       `json:"received"`
	Source   string          `json:"source"`
	Platform string          `json:"platform"`
	Version  string          `json:"version"`
	Build    string          `json:"build"`
	System   string          `json:"system"`
	Handled  bool            `json:"handled"`
	Message  string          `json:"message"`
	Place    string          `json:"place"`
	Stack    string          `json:"stack"`
	Frames   []frame         `json:"frames"`
	Count    int             `json:"count"`
	Context  json.RawMessage `json:"context,omitempty"`
}

type build struct {
	ID         string    `json:"id"`
	Source     string    `json:"source"`
	Platform   string    `json:"platform"`
	Version    string    `json:"version"`
	Patch      int       `json:"patch"`
	Revision   string    `json:"revision"`
	Repository string    `json:"repository"`
	Created    time.Time `json:"created"`
}

type detail struct {
	issue

	Platforms []tally          `json:"platforms"`
	Sources   []tally          `json:"sources"`
	Versions  []tally          `json:"versions"`
	Reports   []report         `json:"reports"`
	Builds    map[string]build `json:"builds"`
}

// Filter narrows the issues listed; an empty field takes everything.
type Filter struct{ State, Platform, Source, Search string }

// Issues prints the issues, the last seen first: a table, or the server's JSON.
func (c *Client) Issues(ctx context.Context, filter Filter, asJSON bool, output io.Writer) error {
	query := url.Values{}
	for name, value := range map[string]string{
		"state": filter.State, "platform": filter.Platform, "source": filter.Source, "q": filter.Search,
	} {
		if value != "" {
			query.Set(name, value)
		}
	}
	var raw json.RawMessage
	if err := c.get(ctx, "/api/issues", query, &raw); err != nil {
		return err
	}
	if asJSON {
		return write(output, raw)
	}
	var issues []issue
	if err := json.Unmarshal(raw, &issues); err != nil {
		return fmt.Errorf("read issues: %w", err)
	}
	if len(issues) == 0 {
		_, err := fmt.Fprintln(output, "No issues.")
		return err
	}
	table := tabwriter.NewWriter(output, 0, 0, columnGap, ' ', 0)
	fmt.Fprintln(table, "ID\tTIMES\tLAST SEEN\tVERSION\tWHAT\tWHERE")
	for _, each := range issues {
		where := each.Top
		if where == "" {
			where = each.Place
		}
		fmt.Fprintf(table, "%d\t%d\t%s\t%s\t%s\t%s\n", each.ID, each.Count, ago(each.LastSeen), each.LastVersion,
			shorten(title(&each), messageWidth), shorten(where, messageWidth))
	}
	return table.Flush()
}

func title(each *issue) string {
	what := each.Type
	if each.Kind != "error" {
		what = each.Kind + ": " + what
	}
	if each.Message != "" {
		what += ": " + each.Message
	}
	return what
}

func shorten(text string, most int) string {
	runes := []rune(text)
	if len(runes) <= most {
		return text
	}
	return string(runes[:most-1]) + "…"
}

func ago(at time.Time) string {
	const day = 24 * time.Hour
	switch since := time.Since(at); {
	case since < time.Minute:
		return "now"
	case since < time.Hour:
		return fmt.Sprintf("%dm ago", int(since.Minutes()))
	case since < day:
		return fmt.Sprintf("%dh ago", int(since.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(since/day))
	}
}

func write(output io.Writer, raw json.RawMessage) error {
	_, err := output.Write(append(raw, '\n'))
	return err
}

// Issue prints one issue: what it is, where it happened, its latest stack and its latest reports.
func (c *Client) Issue(ctx context.Context, id int64, asJSON bool, output io.Writer) error {
	var raw json.RawMessage
	if err := c.get(ctx, "/api/issues/"+strconv.FormatInt(id, 10), nil, &raw); err != nil {
		return err
	}
	if asJSON {
		return write(output, raw)
	}
	var read detail
	if err := json.Unmarshal(raw, &read); err != nil {
		return fmt.Errorf("read issue %d: %w", id, err)
	}
	text := &strings.Builder{}
	fmt.Fprintf(text, "#%d  %s  (%s", read.ID, title(&read.issue), read.State)
	if read.FixedIn != "" {
		fmt.Fprintf(text, " in %s", read.FixedIn)
	}
	fmt.Fprintf(text, ")\n")
	if read.Place != "" {
		fmt.Fprintf(text, "while  %s\n", read.Place)
	}
	fmt.Fprintf(text, "seen   %d times, first %s (%s), last %s (%s)\n", read.Count,
		read.FirstSeen.Format(time.DateOnly), orUnknown(read.FirstVersion),
		read.LastSeen.Format(time.DateOnly), orUnknown(read.LastVersion))
	for name, all := range map[string][]tally{"on    ": read.Platforms, "from  ": read.Sources, "in    ": read.Versions} {
		fmt.Fprintf(text, "%s %s\n", name, tallies(all))
	}
	if len(read.Reports) > 0 {
		describeLatest(text, &read)
	}
	_, err := io.WriteString(output, text.String())
	return err
}

func orUnknown(version string) string {
	if version == "" {
		return "version unknown"
	}
	return version
}

func tallies(all []tally) string {
	parts := []string{}
	for _, each := range all {
		parts = append(parts, fmt.Sprintf("%s ×%d", orUnknown(each.Name), each.Count))
	}
	return strings.Join(parts, ", ")
}

func describeLatest(text *strings.Builder, read *detail) {
	latest := &read.Reports[0]
	fmt.Fprintf(text, "\nLatest stack (%s):\n", origin(latest, read.Builds))
	if len(latest.Frames) == 0 {
		fmt.Fprintln(text, "  none was sent")
	}
	for _, each := range latest.Frames {
		where := each.File
		if each.Line > 0 {
			where = fmt.Sprintf("%s:%d", each.File, each.Line)
		}
		if each.Built && !each.Resolved {
			where += "  (no source map)"
		}
		fmt.Fprintf(text, "  %s  %s\n", each.Function, where)
	}
	if len(latest.Context) > 0 {
		var pretty bytes.Buffer
		if err := json.Indent(&pretty, latest.Context, "  ", "  "); err == nil {
			fmt.Fprintf(text, "\nContext:\n  %s\n", pretty.String())
		}
	}
	fmt.Fprintf(text, "\nLatest reports:\n")
	for i := range min(len(read.Reports), shownReports) {
		each := &read.Reports[i]
		fmt.Fprintf(text, "  %s  ×%d  %s  %s\n", each.Received.Format("2006-01-02 15:04"), each.Count,
			origin(each, read.Builds), each.Message)
	}
}

// origin says what a report came from: its platform, system, version and the commit of its build.
func origin(each *report, builds map[string]build) string {
	parts := []string{each.Source, each.Platform}
	for _, part := range []string{each.System, each.Version} {
		if part != "" {
			parts = append(parts, part)
		}
	}
	if built, ok := builds[each.Build]; ok && built.Revision != "" {
		parts = append(parts, "commit "+built.Revision)
	} else if each.Build != "" {
		parts = append(parts, "build "+each.Build)
	}
	if !each.Handled {
		parts = append(parts, "uncaught")
	}
	return strings.Join(parts, ", ")
}

// Move marks an issue open, fixed or ignored.
func (c *Client) Move(ctx context.Context, id int64, state, fixedIn string) error {
	body := map[string]string{"state": state}
	if fixedIn != "" {
		body["fixedIn"] = fixedIn
	}
	return c.send(ctx, http.MethodPost, "/api/issues/"+strconv.FormatInt(id, 10)+"/state", body, nil)
}

// Builds prints the latest builds CI told of.
func (c *Client) Builds(ctx context.Context, asJSON bool, output io.Writer) error {
	var raw json.RawMessage
	if err := c.get(ctx, "/api/builds", nil, &raw); err != nil {
		return err
	}
	if asJSON {
		return write(output, raw)
	}
	var builds []build
	if err := json.Unmarshal(raw, &builds); err != nil {
		return fmt.Errorf("read builds: %w", err)
	}
	table := tabwriter.NewWriter(output, 0, 0, columnGap, ' ', 0)
	fmt.Fprintln(table, "BUILD\tSOURCE\tPLATFORM\tVERSION\tPATCH\tCOMMIT\tTOLD")
	for _, each := range builds {
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%d\t%s\t%s\n", each.ID, each.Source, each.Platform, each.Version,
			each.Patch, each.Revision, each.Created.Format(time.DateOnly))
	}
	return table.Flush()
}

// NewBuild is what CI says of a build, and the source maps it uploads with it.
type NewBuild struct {
	ID         string            `json:"-"`
	Source     string            `json:"source,omitempty"`
	Platform   string            `json:"platform"`
	Version    string            `json:"version"`
	Patch      int               `json:"patch"`
	Revision   string            `json:"revision"`
	Repository string            `json:"repository"`
	Roots      map[string]string `json:"roots"`
	// Maps are source map files, each as "path" or "path=name of the built file it describes".
	Maps []string `json:"-"`
}

// SaveBuild tells the server of a build, then uploads its source maps.
func (c *Client) SaveBuild(ctx context.Context, build *NewBuild, output io.Writer) error {
	if err := c.send(ctx, http.MethodPut, "/v1/builds/"+url.PathEscape(build.ID), build, nil); err != nil {
		return err
	}
	fmt.Fprintf(output, "build %s\n", build.ID)
	items := parseSourceMaps(build.Maps)
	batches, err := splitSymbolBatches(items)
	if err != nil {
		return err
	}
	batchUnsupported := false
	for _, batch := range batches {
		if err := c.uploadBatch(ctx, batch, &batchUnsupported); err != nil {
			return err
		}
		for _, each := range batch {
			fmt.Fprintf(output, "source map of %s\n", each.Name)
		}
	}
	return nil
}

func parseSourceMaps(specs []string) []SourceMap {
	items := make([]SourceMap, 0, len(specs))
	for _, each := range specs {
		path, name, named := strings.Cut(each, "=")
		if !named {
			name = strings.TrimSuffix(filepath.Base(path), ".map")
		}
		items = append(items, SourceMap{Name: name, Path: path})
	}
	return items
}

func (c *Client) uploadBatch(ctx context.Context, batch []SourceMap, batchUnsupported *bool) error {
	if len(batch) == 1 {
		return c.UploadSourceMap(ctx, batch[0].Name, batch[0].Path)
	}
	if !*batchUnsupported {
		err := c.UploadSourceMaps(ctx, batch)
		if err == nil {
			return nil
		}
		var rejected *refused
		if !errors.As(err, &rejected) ||
			(rejected.Status != http.StatusNotFound && rejected.Status != http.StatusMethodNotAllowed) {
			return err
		}
		*batchUnsupported = true
	}
	return c.uploadSourceMapsConcurrently(ctx, batch)
}

// Query prints what read-only SQL answers: a table, or the server's JSON.
func (c *Client) Query(ctx context.Context, sql string, asJSON bool, output io.Writer) error {
	var raw json.RawMessage
	if err := c.send(ctx, http.MethodPost, "/api/query", map[string]string{"sql": sql}, &raw); err != nil {
		return err
	}
	if asJSON {
		return write(output, raw)
	}
	var answer struct {
		Columns []string `json:"columns"`
		Rows    [][]any  `json:"rows"`
		Cut     bool     `json:"cut"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return fmt.Errorf("read the answer: %w", err)
	}
	table := tabwriter.NewWriter(output, 0, 0, columnGap, ' ', 0)
	fmt.Fprintln(table, strings.Join(answer.Columns, "\t"))
	for _, row := range answer.Rows {
		cells := []string{}
		for _, cell := range row {
			cells = append(cells, strings.NewReplacer("\n", " ", "\t", " ").Replace(fmt.Sprint(cell)))
		}
		fmt.Fprintln(table, strings.Join(cells, "\t"))
	}
	if err := table.Flush(); err != nil {
		return err
	}
	if answer.Cut {
		_, err := fmt.Fprintf(output, "(only the first %d rows)\n", len(answer.Rows))
		return err
	}
	return nil
}
