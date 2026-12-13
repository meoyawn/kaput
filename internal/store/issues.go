package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/meoyawn/kaput/internal/stack"
)

const (
	// keptReports is how many of an issue's latest reports stay whole; its tallies count the rest.
	keptReports = 50
	maxIssues   = 500
	tallyDays   = 30
)

// State is where an issue stands.
type State struct{ value string }

const (
	stateOpen    = "open"
	stateFixed   = "fixed"
	stateIgnored = "ignored"
)

// StateOpen is an issue nobody has dealt with, or one that came back.
func StateOpen() State { return State{stateOpen} }

// StateFixed is an issue whose fix is out: a report from a newer version reopens it.
func StateFixed() State { return State{stateFixed} }

// StateIgnored is an issue that stays out of the way whatever comes.
func StateIgnored() State { return State{stateIgnored} }

func (s State) String() string { return s.value }

// NewStateFromValue parses a state.
func NewStateFromValue(value string) (State, error) {
	switch value {
	case stateOpen, stateFixed, stateIgnored:
		return State{value}, nil
	default:
		return State{}, fmt.Errorf("state %q is none of %s, %s, %s", value, stateOpen, stateFixed, stateIgnored)
	}
}

// Report is one error as a sender told it, with its stack read.
type Report struct {
	ID       int64         `json:"id"`
	Received time.Time     `json:"received"`
	Source   string        `json:"source"`
	Platform Platform      `json:"platform"`
	Version  string        `json:"version"`
	Build    string        `json:"build"`
	System   string        `json:"system"`
	Handled  bool          `json:"handled"`
	Message  string        `json:"message"`
	Place    string        `json:"place"`
	Stack    string        `json:"stack"`
	Frames   []stack.Frame `json:"frames"`
	// Count is how many times it happened before the sender told.
	Count int `json:"count"`
	// Context is an optional JSON object of diagnostic details captured when the fault occurred.
	Context json.RawMessage `json:"context,omitempty"`
}

// Fault is what places a report in an issue.
type Fault struct {
	Fingerprint, Type string
	Kind              Kind
	// Top is the first frame worth reading, as text.
	Top string
}

// Issue is every report of one fault.
type Issue struct {
	ID           int64     `json:"id"`
	Kind         Kind      `json:"kind"`
	Type         string    `json:"type"`
	Message      string    `json:"message"`
	Place        string    `json:"place"`
	Top          string    `json:"top"`
	State        State     `json:"state"`
	FixedIn      string    `json:"fixedIn"`
	FirstSeen    time.Time `json:"firstSeen"`
	LastSeen     time.Time `json:"lastSeen"`
	FirstVersion string    `json:"firstVersion"`
	LastVersion  string    `json:"lastVersion"`
	Count        int       `json:"count"`
	// Platforms are the ones it was seen on.
	Platforms []string `json:"platforms"`
	// Sources are the parts of the product it came from.
	Sources []string `json:"sources"`
}

// Record files a report under its fault's issue, making the issue the first time, and returns the issue's ID.
func (s *Store) Record(ctx context.Context, fault Fault, report *Report) (int64, error) {
	frames, err := json.Marshal(report.Frames)
	if err != nil {
		return 0, fmt.Errorf("write frames: %w", err)
	}
	now := s.now()
	var id int64
	err = s.transact(ctx, func(tx *sql.Tx) error {
		effective, err := effectiveVersion(ctx, tx, report.Version, report.Build)
		if err != nil {
			return err
		}
		var state, fixedIn, lastVersion string
		err = tx.QueryRowContext(ctx, `
			INSERT INTO issues (fingerprint, kind, type, message, place, top, state, first_seen, last_seen,
				first_version, last_version, count)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (fingerprint) DO UPDATE SET
				last_seen = excluded.last_seen, count = count + excluded.count, message = excluded.message,
				place = excluded.place, top = excluded.top
			RETURNING id, state, fixed_in, last_version`,
			fault.Fingerprint, fault.Kind.value, fault.Type, report.Message, report.Place, fault.Top, stateOpen,
			now.Unix(), now.Unix(), effective, effective, report.Count).Scan(&id, &state, &fixedIn, &lastVersion)
		if err != nil {
			return fmt.Errorf("save issue: %w", err)
		}
		if err := advanceIssue(ctx, tx, id, state, fixedIn, lastVersion, effective); err != nil {
			return err
		}
		return s.file(ctx, tx, id, now, report, string(frames))
	})
	return id, err
}

func (s *Store) file(
	ctx context.Context, tx *sql.Tx, issue int64, now time.Time, report *Report, frames string,
) error {
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO reports (issue, received, source, platform, version, build, system, handled, message, place,
			stack, frames, count, context)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		issue, now.Unix(), report.Source, report.Platform.value, report.Version, report.Build, report.System,
		report.Handled, report.Message, report.Place, report.Stack, frames, report.Count,
		string(report.Context)); err != nil {
		return fmt.Errorf("save report: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM reports WHERE issue IS ? AND id <= (
			SELECT id FROM reports WHERE issue IS ? ORDER BY id DESC LIMIT 1 OFFSET ?)`,
		issue, issue, keptReports); err != nil {
		return fmt.Errorf("drop old reports of issue %d: %w", issue, err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO tallies VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT DO UPDATE SET count = count + excluded.count`,
		issue, now.UTC().Format(time.DateOnly), report.Source, report.Platform.value, report.Version,
		report.Count); err != nil {
		return fmt.Errorf("count report: %w", err)
	}
	return nil
}

// VersionWithPatch appends a positive patch number to version so Newer orders patched builds
// after their base release and before the next release.
func VersionWithPatch(version string, patch int) string {
	if version == "" || patch <= 0 {
		return version
	}
	return fmt.Sprintf("%s-patch.%d", version, patch)
}

func effectiveVersion(ctx context.Context, tx *sql.Tx, version, buildID string) (string, error) {
	if buildID == "" {
		return version, nil
	}
	var buildVersion string
	var patch int
	err := tx.QueryRowContext(ctx, "SELECT version, patch FROM builds WHERE id IS ?", buildID).
		Scan(&buildVersion, &patch)
	if errors.Is(err, sql.ErrNoRows) {
		return version, nil
	}
	if err != nil {
		return "", fmt.Errorf("read build %q: %w", buildID, err)
	}
	if version == "" {
		version = buildVersion
	}
	return VersionWithPatch(version, patch), nil
}

func advanceIssue(
	ctx context.Context, tx *sql.Tx, id int64, state, fixedIn, lastVersion, effective string,
) error {
	if effective != "" && (lastVersion == "" || Newer(effective, lastVersion)) {
		if _, err := tx.ExecContext(ctx, "UPDATE issues SET last_version = ? WHERE id IS ?",
			effective, id); err != nil {
			return fmt.Errorf("update version of issue %d: %w", id, err)
		}
	}
	if state == stateFixed && Newer(effective, fixedIn) {
		if _, err := tx.ExecContext(ctx, "UPDATE issues SET state = ?, fixed_in = '' WHERE id IS ?",
			stateOpen, id); err != nil {
			return fmt.Errorf("reopen issue %d: %w", id, err)
		}
	}
	return nil
}

// Newer says whether a version is later than another, comparing their numbers in order. When than
// is unknown, any report counts as newer; when than is known, an unknown version does not reopen it.
func Newer(version, than string) bool {
	if than == "" {
		return true
	}
	if version == "" {
		return false
	}
	a, b := numbers(version), numbers(than)
	for i := range max(len(a), len(b)) {
		var left, right int
		if i < len(a) {
			left = a[i]
		}
		if i < len(b) {
			right = b[i]
		}
		if left != right {
			return left > right
		}
	}
	return false
}

func numbers(version string) []int {
	all := []int{}
	for part := range strings.FieldsFuncSeq(version, func(r rune) bool { return r < '0' || r > '9' }) {
		number, _ := strconv.Atoi(part)
		all = append(all, number)
	}
	return all
}

// Filter narrows a list of issues; an empty field takes everything.
type Filter struct {
	// State, Platform and Source are a state's, a platform's and a sender's names.
	State    string
	Platform string
	Source   string
	// Search is looked for in the type, the message, the place and the top frame.
	Search string
}

const issueColumns = `i.id, i.kind, i.type, i.message, i.place, i.top, i.state, i.fixed_in, i.first_seen, i.last_seen,
	i.first_version, i.last_version, i.count,
	(SELECT group_concat(DISTINCT platform) FROM tallies WHERE issue IS i.id),
	(SELECT group_concat(DISTINCT source) FROM tallies WHERE issue IS i.id)`

// Issues lists issues, the last seen first.
func (s *Store) Issues(ctx context.Context, filter Filter) ([]Issue, error) {
	like := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(filter.Search) + "%"
	rows, err := s.db.QueryContext(ctx, `SELECT `+issueColumns+` FROM issues AS i
		WHERE (?1 IS '' OR i.state IS ?1)
			AND (?2 IS '' OR EXISTS (SELECT 1 FROM tallies WHERE issue IS i.id AND platform IS ?2))
			AND (?3 IS '' OR EXISTS (SELECT 1 FROM tallies WHERE issue IS i.id AND source IS ?3))
			AND (?4 IS '%%' OR i.type LIKE ?4 ESCAPE '\' OR i.message LIKE ?4 ESCAPE '\'
				OR i.place LIKE ?4 ESCAPE '\' OR i.top LIKE ?4 ESCAPE '\')
		ORDER BY i.last_seen DESC, i.id DESC LIMIT ?5`,
		filter.State, filter.Platform, filter.Source, like, maxIssues)
	if err != nil {
		return nil, fmt.Errorf("list issues: %w", err)
	}
	defer rows.Close()
	all := []Issue{}
	for rows.Next() {
		issue, err := scanIssue(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, *issue)
	}
	return all, rows.Err()
}

func scanIssue(row interface{ Scan(dest ...any) error }) (*Issue, error) {
	var issue Issue
	var first, last int64
	var platforms, sources sql.NullString
	err := row.Scan(&issue.ID, &issue.Kind.value, &issue.Type, &issue.Message, &issue.Place, &issue.Top,
		&issue.State.value,
		&issue.FixedIn, &first, &last, &issue.FirstVersion, &issue.LastVersion, &issue.Count,
		&platforms, &sources)
	if err != nil {
		return nil, missing(err)
	}
	issue.FirstSeen, issue.LastSeen = time.Unix(first, 0).UTC(), time.Unix(last, 0).UTC()
	issue.Platforms = splitList(platforms)
	issue.Sources = splitList(sources)
	return &issue, nil
}

func splitList(value sql.NullString) []string {
	if value.String == "" {
		return []string{}
	}
	return strings.Split(value.String, ",")
}

// Tally is how often an issue happened somewhere.
type Tally struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// Detail is an issue with where and when it happened, and its latest reports.
type Detail struct {
	Issue

	Platforms []Tally `json:"platforms"`
	Sources   []Tally `json:"sources"`
	Versions  []Tally `json:"versions"`
	// Days are the last thirty with a report, oldest first.
	Days    []Tally  `json:"days"`
	Reports []Report `json:"reports"`
	// Builds are the ones the reports name, by ID.
	Builds map[string]Build `json:"builds"`
}

// Issue reads one issue whole.
func (s *Store) Issue(ctx context.Context, id int64) (*Detail, error) {
	issue, err := scanIssue(s.db.QueryRowContext(ctx,
		`SELECT `+issueColumns+` FROM issues AS i WHERE i.id IS ?`, id))
	if err != nil {
		return nil, err
	}
	detail := &Detail{Issue: *issue, Builds: map[string]Build{}}
	if err := s.issueTallies(ctx, detail, id); err != nil {
		return nil, err
	}
	if detail.Reports, err = s.reports(ctx, id); err != nil {
		return nil, err
	}
	for i := range detail.Reports {
		name := detail.Reports[i].Build
		if _, known := detail.Builds[name]; known || name == "" {
			continue
		}
		build, err := s.Build(ctx, name)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		detail.Builds[name] = *build
	}
	return detail, nil
}

func (s *Store) issueTallies(ctx context.Context, detail *Detail, id int64) error {
	var err error
	if detail.Platforms, err = readTallies(s.db.QueryContext(ctx,
		"SELECT platform, sum(count) FROM tallies WHERE issue IS ? GROUP BY 1 ORDER BY 2 DESC, 1", id)); err != nil {
		return err
	}
	if detail.Sources, err = readTallies(s.db.QueryContext(ctx,
		"SELECT source, sum(count) FROM tallies WHERE issue IS ? GROUP BY 1 ORDER BY 2 DESC, 1", id)); err != nil {
		return err
	}
	if detail.Versions, err = readTallies(s.db.QueryContext(ctx,
		"SELECT version, sum(count) FROM tallies WHERE issue IS ? GROUP BY 1 ORDER BY 2 DESC, 1", id)); err != nil {
		return err
	}
	detail.Days, err = readTallies(s.db.QueryContext(ctx, `SELECT day, count FROM (
		SELECT day, sum(count) AS count FROM tallies WHERE issue IS ? GROUP BY 1 ORDER BY 1 DESC LIMIT ?
	) ORDER BY 1`, id, tallyDays))
	return err
}

func readTallies(rows *sql.Rows, err error) ([]Tally, error) {
	if err != nil {
		return nil, fmt.Errorf("count reports: %w", err)
	}
	defer rows.Close()
	all := []Tally{}
	for rows.Next() {
		var each Tally
		if err := rows.Scan(&each.Name, &each.Count); err != nil {
			return nil, fmt.Errorf("read count: %w", err)
		}
		all = append(all, each)
	}
	return all, rows.Err()
}

func (s *Store) reports(ctx context.Context, issue int64) ([]Report, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, received, source, platform, version, build, system, handled, message, place, stack, frames,
			count, context
		FROM reports WHERE issue IS ? ORDER BY id DESC`, issue)
	if err != nil {
		return nil, fmt.Errorf("list reports of issue %d: %w", issue, err)
	}
	defer rows.Close()
	all := []Report{}
	for rows.Next() {
		var each Report
		var received int64
		var frames, rawContext string
		if err := rows.Scan(&each.ID, &received, &each.Source, &each.Platform.value, &each.Version, &each.Build,
			&each.System, &each.Handled, &each.Message, &each.Place, &each.Stack, &frames, &each.Count,
			&rawContext); err != nil {
			return nil, fmt.Errorf("read report: %w", err)
		}
		each.Received = time.Unix(received, 0).UTC()
		if err := json.Unmarshal([]byte(frames), &each.Frames); err != nil {
			return nil, fmt.Errorf("read frames of report %d: %w", each.ID, err)
		}
		if rawContext != "" {
			each.Context = json.RawMessage(rawContext)
		}
		all = append(all, each)
	}
	return all, rows.Err()
}

// SetState moves an issue. Fixed remembers fixedIn when given, else the newest known version
// (including patches) across builds and issues of the issue's source(s), so lagging installs on
// older versions do not reopen it and other sources' versions do not interfere.
func (s *Store) SetState(ctx context.Context, id int64, state State, fixedIn string) error {
	return s.transact(ctx, func(tx *sql.Tx) error {
		cutoff := ""
		if state == StateFixed() {
			cutoff = fixedIn
			if cutoff == "" {
				var err error
				cutoff, err = newestKnownVersion(ctx, tx, id)
				if err != nil {
					return err
				}
			}
		}
		result, err := tx.ExecContext(ctx, "UPDATE issues SET state = ?, fixed_in = ? WHERE id IS ?",
			state.value, cutoff, id)
		if err != nil {
			return fmt.Errorf("update issue %d: %w", id, err)
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("count updated issues: %w", err)
		}
		if rows == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func newestKnownVersion(ctx context.Context, tx *sql.Tx, issueID int64) (string, error) {
	sources, err := issueSources(ctx, tx, issueID)
	if err != nil {
		return "", err
	}
	if len(sources) == 0 {
		return newestVersionForSource(ctx, tx, "", "")
	}
	best := ""
	for _, source := range sources {
		best, err = newestVersionForSource(ctx, tx, source, best)
		if err != nil {
			return "", err
		}
	}
	return best, nil
}

func issueSources(ctx context.Context, tx *sql.Tx, issueID int64) ([]string, error) {
	rows, err := tx.QueryContext(ctx, "SELECT DISTINCT source FROM tallies WHERE issue IS ?", issueID)
	if err != nil {
		return nil, fmt.Errorf("list sources of issue %d: %w", issueID, err)
	}
	defer rows.Close()
	all := []string{}
	for rows.Next() {
		var source string
		if err := rows.Scan(&source); err != nil {
			return nil, fmt.Errorf("read source of issue %d: %w", issueID, err)
		}
		all = append(all, source)
	}
	return all, rows.Err()
}

func newestVersionForSource(ctx context.Context, tx *sql.Tx, source, best string) (string, error) {
	best, err := maxBuildVersion(ctx, tx, source, best)
	if err != nil {
		return "", err
	}
	return maxIssueVersion(ctx, tx, source, best)
}

func maxBuildVersion(ctx context.Context, tx *sql.Tx, source, best string) (string, error) {
	rows, err := tx.QueryContext(ctx,
		"SELECT version, patch FROM builds WHERE version IS NOT '' AND (?1 IS '' OR source IS ?1)", source)
	if err != nil {
		return "", fmt.Errorf("list build versions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var version string
		var patch int
		if err := rows.Scan(&version, &patch); err != nil {
			return "", fmt.Errorf("read build version: %w", err)
		}
		candidate := VersionWithPatch(version, patch)
		if best == "" || Newer(candidate, best) {
			best = candidate
		}
	}
	return best, rows.Err()
}

func maxIssueVersion(ctx context.Context, tx *sql.Tx, source, best string) (string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT last_version FROM issues
		WHERE last_version IS NOT ''
			AND (?1 IS '' OR EXISTS (SELECT 1 FROM tallies WHERE issue IS issues.id AND source IS ?1))`,
		source)
	if err != nil {
		return "", fmt.Errorf("list issue versions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var version string
		if err := rows.Scan(&version); err != nil {
			return "", fmt.Errorf("read issue version: %w", err)
		}
		if best == "" || Newer(version, best) {
			best = version
		}
	}
	return best, rows.Err()
}
