package labsaccept

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// MaxWaiverDays is how long after its commit date a waiver may run. A renewal is
// a new commit that edits the entry, so it is reviewed again.
const MaxWaiverDays = 90

const waiverDateLayout = "2006-01-02"

var (
	waiverTestRe  = regexp.MustCompile(`^[A-Za-z0-9_./-]{1,300}$`)
	waiverIssueRe = regexp.MustCompile(`^https://github\.com/[A-Za-z0-9._-]+/[A-Za-z0-9._-]+/issues/[0-9]{1,9}$`)
)

// SDKVersionResolver returns the conduit-connector-sdk version in the go.mod of
// a connector at a commit, or "none" when it requires none.
type SDKVersionResolver func(connector, sha string) (string, error)

// GoModSDKResolver reads go.mod at the pinned SHA from raw.githubusercontent.com.
// A commit SHA is immutable, so the answer cannot move under the lint.
func GoModSDKResolver(connector, sha string) (string, error) {
	if !repoRe.MatchString(connector) || !commitRe.MatchString(sha) {
		return "", errors.New("not a manifest repo and a 40-hex commit")
	}
	c := http.Client{Timeout: 30 * time.Second}
	resp, err := c.Get("https://raw.githubusercontent.com/" + connector + "/" + sha + "/go.mod")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("go.mod: HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	return modVersion(b, "github.com/conduitio/conduit-connector-sdk"), nil
}

// Waiver excuses one skipped or failing acceptance test of one connector at one
// pinned commit, until a date. A waiver is review evidence, not a pass: the
// connector's outcome becomes pass-waived, never pass.
type Waiver struct {
	// Connector is the manifest repo ("conduitio-labs/conduit-connector-<name>").
	Connector string `yaml:"connector"`
	// SHA is the 40-hex commit and must equal the manifest pin.
	SHA string `yaml:"sha"`
	// Test is the exact test name as the runner reports it, for example
	// "TestAcceptance/TestSource_Configure_Success". Its final segment must be one
	// of the cited waivable SDK tests for the connector's SDK version.
	Test string `yaml:"test"`
	// Reason says why the test is skipped or fails.
	Reason string `yaml:"reason"`
	// Issue is the tracking issue (a GitHub issue URL).
	Issue string `yaml:"issue"`
	// Expires is the last day the waiver applies (YYYY-MM-DD, UTC).
	Expires string `yaml:"expires"`

	// Line is the 1-based line of the entry in the file, for blame. Not part of the schema.
	Line int `yaml:"-"`
}

// ExpiryTime returns the instant the waiver stops applying: the end of its
// Expires day, UTC. Malformed dates return the zero time, which is always expired.
func (w Waiver) ExpiryTime() time.Time {
	d, err := time.Parse(waiverDateLayout, w.Expires)
	if err != nil {
		return time.Time{}
	}
	return d.Add(24 * time.Hour)
}

// Expired reports whether the waiver no longer applies at now.
func (w Waiver) Expired(now time.Time) bool { return !now.Before(w.ExpiryTime()) }

// AppliedWaiver is a waiver that covered a test in a run. It is recorded in the
// result and in matrix.json.
type AppliedWaiver struct {
	Test    string `json:"test"`
	Result  string `json:"result"` // skip or fail
	Reason  string `json:"reason"`
	Issue   string `json:"issue"`
	Expires string `json:"expires"`
}

// Waivers is the content of waivers.yaml.
type Waivers []Waiver

// ParseWaivers strictly decodes waivers.yaml: unknown fields are an error, and
// every field is validated. It does not check dates against git; LintWaivers
// does. Pass a nil manifest to skip the cross-check against the manifest pins.
//
// resolve gives the conduit-connector-sdk version a connector's go.mod requires
// at a pinned SHA (see GoModSDKResolver). Waivable tests are listed per SDK
// version, so a waiver whose version cannot be read, or has no cited list, is a
// lint error. A nil resolve refuses every waiver.
func ParseWaivers(r io.Reader, m Manifest, resolve SDKVersionResolver) (Waivers, error) {
	data, err := io.ReadAll(io.LimitReader(r, 1<<20))
	if err != nil {
		return nil, err
	}
	var root yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&root); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, nil
		}
		return nil, fmt.Errorf("waivers: %w", err)
	}
	var ws Waivers
	strict := yaml.NewDecoder(bytes.NewReader(data))
	strict.KnownFields(true)
	if err := strict.Decode(&ws); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("waivers: %w", err)
	}
	if root.Kind == yaml.DocumentNode && len(root.Content) == 1 && root.Content[0].Kind == yaml.SequenceNode {
		for i, n := range root.Content[0].Content {
			if i < len(ws) {
				ws[i].Line = n.Line
			}
		}
	}
	var probs []string
	seen := map[string]bool{}
	sdkCache := map[string]string{}
	for i, w := range ws {
		sdk, sdkErr := "", error(nil)
		switch {
		case resolve == nil:
			sdkErr = errors.New("no way to read the connector's SDK version")
		case !repoRe.MatchString(w.Connector) || !commitRe.MatchString(w.SHA):
			// reported by lint below
		default:
			k := w.Connector + "@" + w.SHA
			if v, ok := sdkCache[k]; ok {
				sdk = v
			} else if sdk, sdkErr = resolve(w.Connector, w.SHA); sdkErr == nil {
				sdkCache[k] = sdk
			}
		}
		for _, s := range w.lint(m, sdk, sdkErr) {
			probs = append(probs, fmt.Sprintf("waiver %d (%s %s): %s", i, w.Connector, w.Test, s))
		}
		k := w.Connector + "\x00" + w.SHA + "\x00" + w.Test
		if seen[k] {
			probs = append(probs, fmt.Sprintf("waiver %d: duplicate of an earlier waiver for %s %s", i, w.Connector, w.Test))
		}
		seen[k] = true
	}
	if len(probs) > 0 {
		return nil, errors.New("waivers lint failed:\n  " + strings.Join(probs, "\n  "))
	}
	return ws, nil
}

// LoadWaivers reads and validates the waivers file. A missing file is an error:
// a caller that wants no waivers passes no path.
func LoadWaivers(path string, m Manifest, resolve SDKVersionResolver) (Waivers, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ParseWaivers(f, m, resolve)
}

func (w Waiver) lint(m Manifest, sdk string, sdkErr error) []string {
	var p []string
	if !repoRe.MatchString(w.Connector) {
		p = append(p, fmt.Sprintf("connector %q must match conduitio-labs/conduit-connector-<name>", w.Connector))
	}
	if !commitRe.MatchString(w.SHA) {
		p = append(p, fmt.Sprintf("sha %q must be a 40-hex SHA", w.SHA))
	}
	if m != nil {
		if e, ok := m.Find(w.Connector); !ok {
			p = append(p, "connector is not in manifest.yaml")
		} else if commitRe.MatchString(w.SHA) && e.Commit != w.SHA {
			p = append(p, fmt.Sprintf("sha %s is not the manifest pin %s; a waiver is reviewed against one commit, re-review it when the pin moves", w.SHA, e.Commit))
		}
	}
	if !waiverTestRe.MatchString(w.Test) {
		p = append(p, fmt.Sprintf("test %q must be one exact test name (letters, digits, _ . / -)", w.Test))
	} else if !strings.Contains(w.Test, "/") {
		p = append(p, fmt.Sprintf("test %q is a top-level test; waivers cover subtests only", w.Test))
	}
	switch {
	case sdkErr != nil:
		p = append(p, fmt.Sprintf("cannot read the connector's SDK version at %s: %v", short(w.SHA), sdkErr))
	case repoRe.MatchString(w.Connector) && commitRe.MatchString(w.SHA):
		if ok, why := CheckWaivable(sdk, w.Test); !ok {
			p = append(p, fmt.Sprintf("test %q cannot be waived: %s", w.Test, why))
		}
	}
	if strings.TrimSpace(w.Reason) == "" || len(w.Reason) > MaxString {
		p = append(p, fmt.Sprintf("reason must be 1 to %d bytes", MaxString))
	}
	if !waiverIssueRe.MatchString(w.Issue) {
		p = append(p, fmt.Sprintf("issue %q must be a GitHub issue URL", w.Issue))
	}
	if _, err := time.Parse(waiverDateLayout, w.Expires); err != nil {
		p = append(p, fmt.Sprintf("expires %q must be a date, YYYY-MM-DD", w.Expires))
	}
	return p
}

// CheckWaiverDates enforces the 90-day cap. commitDates[i] is the commit date of
// ws[i]: the date of the latest commit that touched the entry. An expiry before
// the commit date is also refused (a waiver born expired). An expired waiver is
// not an error here: it is simply inert, and every run reports it.
func CheckWaiverDates(ws Waivers, commitDates []time.Time) error {
	if len(commitDates) != len(ws) {
		return fmt.Errorf("have %d commit dates for %d waivers", len(commitDates), len(ws))
	}
	var probs []string
	for i, w := range ws {
		exp, err := time.Parse(waiverDateLayout, w.Expires)
		if err != nil {
			probs = append(probs, fmt.Sprintf("waiver %d (%s %s): expires is not a date", i, w.Connector, w.Test))
			continue
		}
		cd := commitDates[i].UTC().Truncate(24 * time.Hour)
		if limit := cd.AddDate(0, 0, MaxWaiverDays); exp.After(limit) {
			probs = append(probs, fmt.Sprintf("waiver %d (%s %s): expires %s is more than %d days after its commit date %s (latest allowed %s); a renewal is a new reviewed commit",
				i, w.Connector, w.Test, w.Expires, MaxWaiverDays, cd.Format(waiverDateLayout), limit.Format(waiverDateLayout)))
		}
	}
	if len(probs) > 0 {
		return errors.New("waivers lint failed:\n  " + strings.Join(probs, "\n  "))
	}
	return nil
}

// WaiverCommitDates returns, for each waiver, the committer date of the latest
// commit that touched any line of its entry in the file (git blame). Lines not
// yet committed count as now, so a new entry is dated at lint time. It needs the
// full history: a shallow checkout would date every entry at the checkout commit.
func WaiverCommitDates(file string, ws Waivers, now time.Time) ([]time.Time, error) {
	if len(ws) == 0 {
		return nil, nil
	}
	out, err := exec.Command("git", "blame", "--porcelain", "--", file).Output()
	if err != nil {
		return nil, fmt.Errorf("git blame %s: %w", file, err)
	}
	perLine := map[int]time.Time{}
	var cur int
	var lines []string = strings.Split(string(out), "\n")
	commitTime := map[string]time.Time{}
	var sha string
	for _, l := range lines {
		f := strings.Fields(l)
		if len(f) >= 3 && len(f[0]) == 40 && isHex(f[0]) {
			sha = f[0]
			n, err := strconv.Atoi(f[2])
			if err != nil {
				return nil, fmt.Errorf("unparseable blame line %q", l)
			}
			cur = n
			continue
		}
		if len(f) == 2 && f[0] == "committer-time" {
			sec, err := strconv.ParseInt(f[1], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("unparseable committer-time %q", l)
			}
			commitTime[sha] = time.Unix(sec, 0).UTC()
		}
		if strings.HasPrefix(l, "\t") {
			t := commitTime[sha]
			if strings.Trim(sha, "0") == "" {
				t = now
			}
			perLine[cur] = t
		}
	}
	// An entry spans from its own line to the line before the next entry.
	starts := make([]int, len(ws))
	for i, w := range ws {
		if w.Line <= 0 {
			return nil, fmt.Errorf("waiver %d has no line number", i)
		}
		starts[i] = w.Line
	}
	sorted := append([]int(nil), starts...)
	sort.Ints(sorted)
	endOf := func(start int) int {
		for _, s := range sorted {
			if s > start {
				return s - 1
			}
		}
		return len(perLine)
	}
	dates := make([]time.Time, len(ws))
	for i, w := range ws {
		var latest time.Time
		for ln := w.Line; ln <= endOf(w.Line); ln++ {
			if t, ok := perLine[ln]; ok && t.After(latest) {
				latest = t
			}
		}
		if latest.IsZero() {
			return nil, fmt.Errorf("no blame data for waiver %d at line %d", i, w.Line)
		}
		dates[i] = latest
	}
	return dates, nil
}

func isHex(s string) bool {
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// WaiverEval is the outcome of matching a connector's waivers against a run.
type WaiverEval struct {
	// Applied maps test name to the waiver that covers it.
	Applied map[string]Waiver
	// Notes explain every waiver of this connector that did not apply, in
	// file order. Reported, never failing.
	Notes []string
}

// EvaluateWaivers decides which of a connector's waivers apply to a run.
//
// sdkVersion is the connector's conduit-connector-sdk version from its go.mod at
// sha. Fail closed: a waiver applies only when connector, SHA and test all match
// exactly, it has not expired, the test is one of the cited waivable tests of
// that SDK version (CheckWaivable; an SDK version with no cited list refuses
// every waiver), and the test ran and ended in skip or fail. A test that crashed (incomplete) is
// never waivable. Every other waiver of the connector produces a note.
//
// The allowlist is checked here as well as in the linter, so a waiver that slips
// past lint (an unlinted file, a renamed SDK test) is still ignored.
func EvaluateWaivers(ws Waivers, connector, sha, sdkVersion string, tests []TestResult, now time.Time) WaiverEval {
	final := map[string]string{}
	for _, t := range tests {
		final[t.Name] = t.Result
	}
	ev := WaiverEval{Applied: map[string]Waiver{}}
	for _, w := range ws {
		if w.Connector != connector {
			continue
		}
		res, ran := final[w.Test]
		switch {
		case !strings.Contains(w.Test, "/"):
			ev.Notes = append(ev.Notes, fmt.Sprintf("%s: waiver ignored, waivers cover subtests only", w.Test))
		case !waivableOK(sdkVersion, w.Test):
			_, why := CheckWaivable(sdkVersion, w.Test)
			ev.Notes = append(ev.Notes, fmt.Sprintf("%s: waiver ignored, never waivable (%s)", w.Test, why))
		case w.SHA != sha:
			ev.Notes = append(ev.Notes, fmt.Sprintf("%s: waiver ignored, it is for commit %s and this run is at %s", w.Test, short(w.SHA), short(sha)))
		case w.Expired(now):
			ev.Notes = append(ev.Notes, fmt.Sprintf("%s: waiver expired on %s, so the test counts again", w.Test, w.Expires))
		case !ran:
			ev.Notes = append(ev.Notes, fmt.Sprintf("%s: waiver unused, the test did not run", w.Test))
		case res == "pass":
			ev.Notes = append(ev.Notes, fmt.Sprintf("%s: waiver unused, the test passed; remove it", w.Test))
		case res == "incomplete":
			ev.Notes = append(ev.Notes, fmt.Sprintf("%s: waiver ignored, the test did not complete (crash or hang is never waivable)", w.Test))
		case len(integrityNotPassed(sdkVersion, w.Test, final)) > 0:
			ev.Notes = append(ev.Notes, fmt.Sprintf("%s: waiver ignored, its parent is not a real SDK suite instance: the sibling integrity tests did not all run and pass (%s)",
				w.Test, strings.Join(integrityNotPassed(sdkVersion, w.Test, final), ", ")))
		default:
			if _, dup := ev.Applied[w.Test]; !dup {
				ev.Applied[w.Test] = w
			}
		}
	}
	return ev
}

// integrityNotPassed anchors a waiver to a real suite instance. A waiver names a
// waivable test by its final segment, but the connector defines the nodes above
// it: a wrapper it names TestSource_Configure_Success and skips would otherwise
// excuse a mode in which no integrity test ran. The waived node's parent must
// have, as direct children in this run, every denied test of the SDK version,
// each ending in pass. It returns the ones that did not.
//
// Only the denied tests on the waived test's side are required (see
// SDKSuite.siblingsRequired): for a source-only or destination-only connector
// the SDK skips the other side, and requiring those would make every waiver
// for such a connector inert. A connector with both sides whose other side
// fails is still not pass-waived, because that failure is uncovered.
func integrityNotPassed(sdkVersion, test string, final map[string]string) []string {
	suite, ok := SDKSuites[sdkVersion]
	if !ok {
		return []string{"no cited suite"}
	}
	parent := test[:strings.LastIndex(test, "/")]
	last := test[strings.LastIndex(test, "/")+1:]
	var bad []string
	for _, d := range suite.siblingsRequired(last) {
		if final[parent+"/"+d.Name] != "pass" {
			bad = append(bad, d.Name)
		}
	}
	return bad
}

func waivableOK(sdk, test string) bool { ok, _ := CheckWaivable(sdk, test); return ok }

func short(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

// Uncovered splits the non-pass tests of the acceptance tree into the ones a
// waiver set does not cover: skips, leaf failures and incomplete tests. A
// failing test that has a failing descendant is a propagation of that failure,
// not a failure of its own, and is judged by its descendants. tests must
// already be restricted to the acceptance tree.
type uncovered struct {
	skips, fails, incomplete []string // names not covered
	waivedSkips, waivedFails []string
}

func partitionNonPass(tests []TestResult, applied map[string]Waiver) uncovered {
	var u uncovered
	failing := map[string]bool{}
	for _, t := range tests {
		if t.Result == "fail" {
			failing[t.Name] = true
		}
	}
	hasFailingChild := func(n string) bool {
		for f := range failing {
			if strings.HasPrefix(f, n+"/") {
				return true
			}
		}
		return false
	}
	for _, t := range tests {
		_, ok := applied[t.Name]
		switch t.Result {
		case "skip":
			if ok {
				u.waivedSkips = append(u.waivedSkips, t.Name)
			} else {
				u.skips = append(u.skips, t.Name)
			}
		case "fail":
			if hasFailingChild(t.Name) {
				continue
			}
			if ok {
				u.waivedFails = append(u.waivedFails, t.Name)
			} else {
				u.fails = append(u.fails, t.Name)
			}
		case "incomplete":
			u.incomplete = append(u.incomplete, t.Name)
		}
	}
	return u
}

// appliedList renders the waivers that covered a skip or a failure, sorted by test name.
func appliedList(applied map[string]Waiver, names []string, tests []TestResult) []AppliedWaiver {
	final := map[string]string{}
	for _, t := range tests {
		final[t.Name] = t.Result
	}
	var out []AppliedWaiver
	for _, n := range names {
		w := applied[n]
		out = append(out, AppliedWaiver{Test: n, Result: final[n], Reason: Sanitize(w.Reason), Issue: w.Issue, Expires: w.Expires})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Test < out[j].Test })
	return out
}
