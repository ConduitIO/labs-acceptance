package labsaccept

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Outcome is the result class for one connector. Only OutcomePass can ever be
// listed, and even a pass is not listable while the integrity gate is absent.
type Outcome string

const (
	OutcomePass       Outcome = "pass"
	OutcomePassWaived Outcome = "pass-waived"
	// OutcomeAtMostOnce is the result of a connector the manifest declares
	// at-most-once whose only non-passes are skips inherent to that delivery
	// guarantee. It is not a pass, and it is never listable on its own.
	OutcomeAtMostOnce   Outcome = "at-most-once"
	OutcomeFail         Outcome = "fail"
	OutcomeSkipped      Outcome = "skipped"
	OutcomeNoTest       Outcome = "no-test"
	OutcomeFake         Outcome = "fake"
	OutcomeFlaky        Outcome = "flaky"
	OutcomeNeedsSecrets Outcome = "needs-secrets"
	OutcomeBuildFail    Outcome = "build-failed"
	OutcomeTimeout      Outcome = "timeout"
	OutcomePending      Outcome = "pending"
	OutcomeInfraFail    Outcome = "infra-failed"
	OutcomeIntegrity    Outcome = "data-integrity-open"
	// OutcomeUnlisted is a decision, not a result: the manifest says the connector is not evaluated and not
	// listed, and why. It is never produced by a run and never listable.
	OutcomeUnlisted Outcome = "unlisted"
)

// AllOutcomes is the closed set, in display order.
var AllOutcomes = []Outcome{
	OutcomeIntegrity, OutcomePass, OutcomePassWaived, OutcomeAtMostOnce, OutcomeFail, OutcomeSkipped, OutcomeNoTest, OutcomeFake,
	OutcomeFlaky, OutcomeNeedsSecrets, OutcomeBuildFail, OutcomeTimeout, OutcomePending, OutcomeInfraFail, OutcomeUnlisted,
}

// passLike reports whether o is an outcome that needs the same repeatability
// and real-system checks as a pass: pass, pass-waived and at-most-once. None of
// them may come from a fake system, and a run that disagrees with its
// predecessor is flaky.
func (o Outcome) passLike() bool {
	return o == OutcomePass || o == OutcomePassWaived || o == OutcomeAtMostOnce
}

// Valid reports whether o is in the closed set.
func (o Outcome) Valid() bool {
	for _, a := range AllOutcomes {
		if a == o {
			return true
		}
	}
	return false
}

// Event is one `go test -json` (test2json) event.
type Event struct {
	Action  string `json:"Action"`
	Package string `json:"Package"`
	Test    string `json:"Test"`
	Output  string `json:"Output"`
}

// ParseEvents reads a test2json stream. A line that is not a JSON event is an
// error: an unparseable stream is never evidence of anything.
func ParseEvents(r io.Reader) ([]Event, error) {
	var evs []Event
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 8<<20)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var ev Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil || ev.Action == "" {
			return nil, fmt.Errorf("event stream line %d is not a test2json event", n)
		}
		evs = append(evs, ev)
	}
	return evs, sc.Err()
}

// Exit is how the test binary process ended. It is evidence independent of the
// event stream, which is produced by parsing the binary's own stdout.
type Exit struct {
	Code     int
	TimedOut bool
}

// TestResult is the final state of one test or subtest.
type TestResult struct {
	Name   string `json:"name"`
	Result string `json:"result"` // pass, fail, skip or incomplete
}

// Classification is the verdict on one run of the test binary.
type Classification struct {
	Outcome Outcome
	Reason  string
	Tests   []TestResult // sorted by name
	// Skips lists the skipped tests that are not side-absent.
	Skips []string
	// SideAbsent lists the tests skipped by the SDK because the connector lacks
	// that side, accepted as such because the manifest declares the connector
	// one-sided and every absent-side test skipped with the SDK's exact message.
	SideAbsent []string
	// Waived lists the waivers that covered a skip or failure when Outcome is
	// pass-waived. It is empty for every other outcome.
	Waived []AppliedWaiver
	// WaiverNotes explains the connector's waivers that did not apply.
	WaiverNotes []string
}

// WaiverContext carries the reviewed waivers into the classifier. The zero value
// has no waivers, so Classify behaves exactly as it did before waivers existed.
type WaiverContext struct {
	Connector string
	SHA       string
	// SDKVersion is the connector's conduit-connector-sdk version from go.mod at SHA.
	SDKVersion string
	Waivers    Waivers
	Now        time.Time
	// Delivery is the manifest entry's delivery declaration ("" or
	// DeliveryAtMostOnce). The zero value changes nothing.
	Delivery string
	// Sides is the manifest entry's sides declaration ("", SidesSource or
	// SidesDestination).
	Sides string
	// DestinationUnverified is the manifest's destination_verification_reason
	// when destination_verification is none, else empty.
	DestinationUnverified string
}

// Classify turns one run's event stream and exit status into an outcome.
//
// Invariant: pass requires all of (a) exit status 0, (b) at least one top-level
// test matching run, (c) every matching top-level test and every subtest
// beneath it ended in pass, (d) no skip anywhere beneath a matching test, (e)
// at least one subtest passed beneath each matching test, (f) no package-level
// fail event. Everything else is a non-pass. Exit status and event stream
// disagreeing is a fail, not a pass.
func Classify(evs []Event, exit Exit, run *regexp.Regexp) Classification {
	return ClassifyWithWaivers(evs, exit, run, WaiverContext{})
}

// ClassifyWithWaivers is Classify with reviewed waivers. A run whose only
// non-pass results are skips or failures covered by active waivers is
// pass-waived, never pass. Everything else about the invariant above holds: a
// waiver does not excuse a non-matching exit status, a crashed or hung test, a
// failure it does not name, or a test outside the SDK version's cited waivable list (see EvaluateWaivers).
//
// With waived failures the binary exits 1 and the parents of a failing subtest
// report fail too; those are accepted only because every leaf failure beneath
// them is waived. Exit status 2 (panic) or any other code is never explained.
func ClassifyWithWaivers(evs []Event, exit Exit, run *regexp.Regexp, wc WaiverContext) Classification {
	final := map[string]string{}
	outputs := map[string]string{}
	var order []string
	pkgFail := false
	for _, ev := range evs {
		if ev.Action == "output" && ev.Test != "" && len(outputs[ev.Test]) < 4096 {
			outputs[ev.Test] += ev.Output
		}
		if ev.Test == "" {
			if ev.Action == "fail" {
				pkgFail = true
			}
			continue
		}
		switch ev.Action {
		case "run", "pause", "cont":
			if _, ok := final[ev.Test]; !ok {
				final[ev.Test] = "incomplete"
				order = append(order, ev.Test)
			}
		case "pass", "fail", "skip":
			if _, ok := final[ev.Test]; !ok {
				order = append(order, ev.Test)
			}
			final[ev.Test] = ev.Action
		}
	}
	sort.Strings(order)
	c := Classification{}
	for _, n := range order {
		c.Tests = append(c.Tests, TestResult{Name: n, Result: final[n]})
	}

	if exit.TimedOut {
		c.Outcome, c.Reason = OutcomeTimeout, "test binary exceeded its timeout and was killed"
		return c
	}

	var tops []string
	for _, n := range order {
		if !strings.Contains(n, "/") && run.MatchString(n) {
			tops = append(tops, n)
		}
	}
	inTree := func(n string) bool {
		for _, t := range tops {
			if n == t || strings.HasPrefix(n, t+"/") {
				return true
			}
		}
		return false
	}
	var treeTests []TestResult
	for _, n := range order {
		if inTree(n) {
			treeTests = append(treeTests, TestResult{Name: n, Result: final[n]})
		}
	}
	// Side-absent skips: only for a manifest-declared one-sided connector, only
	// when every test of the absent side skipped with the SDK's exact message.
	absent, absentNotes := sideAbsent(wc.Sides, wc.SDKVersion, tops, final, outputs)
	for _, n := range order {
		if inTree(n) && final[n] == "skip" {
			if absent[n] {
				c.SideAbsent = append(c.SideAbsent, n)
			} else {
				c.Skips = append(c.Skips, n)
			}
		}
	}

	// Waivers: decide which skips and leaf failures are covered. With no waivers
	// every set below is empty and the classifier is exactly what it was.
	ev := EvaluateWaivers(wc.Waivers, wc.Connector, wc.SHA, wc.SDKVersion, treeTests, wc.Now)
	c.WaiverNotes = append(ev.Notes, absentNotes...)
	u := partitionNonPass(treeTests, ev.Applied)
	u.skips = withoutNames(u.skips, absent)
	failureWaived := len(u.waivedFails) > 0
	// Go exits 1 when a test fails and 2 on a panic or build problem. A waived
	// failure explains exit status 1 and nothing else.
	exitUnexplained := exit.Code != 0 && !(exit.Code == 1 && failureWaived && len(u.fails) == 0 && len(u.incomplete) == 0)

	// At-most-once: the manifest says the system loses messages by protocol. The
	// skips in u.skips may then be inherent to that (see inherentSkips). Nothing
	// else changes: a failure, a crash, a bad exit status or a skip outside the
	// cited inherent set is judged exactly as before.
	amo := wc.Delivery == DeliveryAtMostOnce
	amoSkips, amoWhy := false, ""
	if amo && len(u.skips) > 0 {
		amoSkips, amoWhy = inherentSkips(wc.SDKVersion, u.skips, tops, final)
	}

	switch {
	case len(tops) == 0 && exit.Code != 0:
		c.Outcome, c.Reason = OutcomeFail, fmt.Sprintf("exit status %d and no test matched %s", exit.Code, run)
	case len(tops) == 0:
		c.Outcome, c.Reason = OutcomeNoTest, fmt.Sprintf("no test matched %s; zero events is not a pass", run)
	case exitUnexplained:
		c.Outcome, c.Reason = OutcomeFail, fmt.Sprintf("test binary exited with status %d", exit.Code)
	case pkgFail && !failureWaived:
		c.Outcome, c.Reason = OutcomeFail, "package-level fail event with exit status 0: event stream and exit status disagree"
	case len(u.fails) > 0 || len(u.incomplete) > 0:
		bad := append(append([]string{}, u.fails...), u.incomplete...)
		sort.Strings(bad)
		c.Outcome, c.Reason = OutcomeFail, fmt.Sprintf("event stream and exit status disagree: %s ended %s with exit status 0", bad[0], final[bad[0]])
	case len(u.skips) > 0 && !amoSkips:
		c.Outcome, c.Reason = OutcomeSkipped, fmt.Sprintf("%d acceptance test(s) skipped without a waiver, first %s; a skip is not a pass", len(u.skips), u.skips[0])
		if len(ev.Notes) > 0 {
			c.Reason += "; waiver refused: " + ev.Notes[0]
		}
		if amo {
			c.Reason += "; at-most-once refused: " + amoWhy
		}
	default:
		for _, t := range tops {
			// A top-level fail is acceptable only as the propagation of waived
			// leaf failures; a top-level test cannot itself be waived, so with no
			// uncovered failure above it can only be that.
			if final[t] != "pass" && !(final[t] == "fail" && failureWaived) {
				c.Outcome, c.Reason = OutcomeFail, fmt.Sprintf("top-level test %s did not report pass", t)
				return c
			}
			sub := 0
			for _, n := range order {
				if strings.HasPrefix(n, t+"/") && final[n] == "pass" {
					sub++
				}
			}
			if sub == 0 {
				c.Outcome, c.Reason = OutcomeNoTest, fmt.Sprintf("%s passed but no acceptance case ran beneath it", t)
				return c
			}
		}
		unverified := ""
		if wc.DestinationUnverified != "" {
			unverified = "; destination not verified, so TestDestination_Write_Success is not evidence: " + Sanitize(wc.DestinationUnverified)
		}
		if amo {
			// A declared at-most-once connector is never pass or pass-waived: the
			// label is the point. Waivers that applied are still recorded.
			if len(u.waivedSkips)+len(u.waivedFails) > 0 {
				c.Waived = appliedList(ev.Applied, append(append([]string{}, u.waivedSkips...), u.waivedFails...), treeTests)
			}
			c.Outcome = OutcomeAtMostOnce
			if len(u.skips) > 0 {
				c.Reason = fmt.Sprintf("acceptance tests ran and passed except %d skip(s) inherent to at-most-once delivery (%s); not a pass", len(u.skips), strings.Join(u.skips, ", "))
			} else {
				c.Reason = "acceptance tests ran and passed; the manifest declares at-most-once delivery, so the result is at-most-once, not pass"
			}
			c.Reason += unverified
			return c
		}
		if unverified != "" {
			// Fail closed: a pass whose destination test cannot observe delivery
			// would read as destination evidence it is not.
			c.Outcome, c.Reason = OutcomeSkipped, "acceptance tests ran and passed"+unverified+"; not a pass"
			return c
		}
		if len(u.waivedSkips)+len(u.waivedFails) > 0 {
			c.Waived = appliedList(ev.Applied, append(append([]string{}, u.waivedSkips...), u.waivedFails...), treeTests)
			c.Outcome = OutcomePassWaived
			c.Reason = fmt.Sprintf("acceptance tests ran and passed except %d test(s) covered by reviewed waivers; not a pass", len(c.Waived))
			return c
		}
		c.Outcome, c.Reason = OutcomePass, "acceptance tests ran, none skipped, all passed, exit status 0"
	}
	return c
}

// Counts summarises test results for a run record.
func (c Classification) Counts() (total, pass, skip, fail int) {
	for _, t := range c.Tests {
		total++
		switch t.Result {
		case "pass":
			pass++
		case "skip":
			skip++
		default:
			fail++
		}
	}
	return
}

// inherentSkips reports whether every skipped test in skips is inherent to
// at-most-once delivery for the SDK version, and if not, why not. Fail closed:
//
//   - the SDK version must have a cited suite (an unknown version has no list);
//   - each skip must be exactly <matching top-level test>/<denied test name>,
//     with the name marked AtMostOnce in SDKSuites, so a connector-defined
//     wrapper or a nested node never qualifies;
//   - under each such parent every other denied test must have passed, so the
//     parent is a real SDK suite instance and the checks that do not need replay
//     (teardown of an opened source, destination writes) all ran.
//
// It never excuses a failure or a crash: those are not in skips.
func inherentSkips(sdkVersion string, skips, tops []string, final map[string]string) (bool, string) {
	suite, ok := SDKSuites[sdkVersion]
	if !ok {
		return false, fmt.Sprintf("no cited acceptance-suite list for conduit-connector-sdk %s", sdkVersion)
	}
	isTop := map[string]bool{}
	for _, t := range tops {
		isTop[t] = true
	}
	parents := map[string]bool{}
	for _, sk := range skips {
		parent, name, found := strings.Cut(sk, "/")
		switch {
		case !found || strings.Contains(name, "/") || !isTop[parent]:
			return false, fmt.Sprintf("%s is not a direct subtest of an acceptance test", sk)
		case suite.inherentAtMostOnce(name) == "":
			return false, fmt.Sprintf("%s is not inherent to at-most-once delivery", name)
		}
		parents[parent] = true
	}
	for parent := range parents {
		for _, d := range suite.Denied {
			if d.AtMostOnce != "" {
				continue
			}
			if final[parent+"/"+d.Name] != "pass" {
				return false, fmt.Sprintf("%s/%s did not pass; only the replay-dependent tests may be skipped", parent, d.Name)
			}
		}
	}
	return true, ""
}

// sideAbsent decides which skipped tests are side-absent. All of these must
// hold, else none are and every such skip stays uncovered (fail closed):
//
//   - the manifest declares the connector one-sided (sides);
//   - the SDK version has a cited suite;
//   - under a matching top-level test, every test of the absent side is skipped;
//   - each of those skips printed exactly the SDK's message at the cited line
//     of skipIfNoSource or skipIfNoDestination.
//
// It is evaluated per top-level test; a parent that fails any condition
// contributes nothing. The second result explains each refusal.
func sideAbsent(sides, sdkVersion string, tops []string, final, outputs map[string]string) (map[string]bool, []string) {
	got := map[string]bool{}
	if sides != SidesSource && sides != SidesDestination {
		return got, nil
	}
	suite, ok := SDKSuites[sdkVersion]
	if !ok {
		return got, []string{fmt.Sprintf("side-absent skips refused: no cited acceptance-suite list for conduit-connector-sdk %s", sdkVersion)}
	}
	names, want := suite.absent(sides)
	var notes []string
	for _, top := range tops {
		var set []string
		bad := ""
		for _, n := range names {
			full := top + "/" + n
			switch {
			case final[full] != "skip":
				bad = fmt.Sprintf("%s did not skip (%q)", full, final[full])
			case !skipMessageIs(outputs[full], want):
				bad = fmt.Sprintf("%s skipped without the SDK's message %q at acceptance_testing.go:%d", full, want.Message, want.Line)
			}
			if bad != "" {
				break
			}
			set = append(set, full)
		}
		if bad != "" {
			notes = append(notes, "side-absent skips refused under "+top+": "+bad)
			continue
		}
		for _, f := range set {
			got[f] = true
		}
	}
	return got, notes
}

var skipLineRe = regexp.MustCompile(`^\s*acceptance_testing\.go:([0-9]+): (.*?)\s*$`)

// skipMessageIs reports whether the test's output has a line that is exactly
// the SDK's skip: file, cited line and message.
func skipMessageIs(output string, want AbsentSkip) bool {
	for _, l := range strings.Split(output, "\n") {
		m := skipLineRe.FindStringSubmatch(l)
		if m != nil && m[1] == strconv.Itoa(want.Line) && m[2] == want.Message {
			return true
		}
	}
	return false
}

func withoutNames(names []string, drop map[string]bool) []string {
	var out []string
	for _, n := range names {
		if !drop[n] {
			out = append(out, n)
		}
	}
	return out
}
