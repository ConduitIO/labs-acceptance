package labsaccept

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
)

// Outcome is the result class for one connector. Only OutcomePass can ever be
// listed, and even a pass is not listable while the integrity gate is absent.
type Outcome string

const (
	OutcomePass         Outcome = "pass"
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
)

// AllOutcomes is the closed set, in display order.
var AllOutcomes = []Outcome{
	OutcomeIntegrity, OutcomePass, OutcomeFail, OutcomeSkipped, OutcomeNoTest, OutcomeFake,
	OutcomeFlaky, OutcomeNeedsSecrets, OutcomeBuildFail, OutcomeTimeout, OutcomePending, OutcomeInfraFail,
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
	Skips   []string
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
	final := map[string]string{}
	var order []string
	pkgFail := false
	for _, ev := range evs {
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
	var failed []string
	for _, n := range order {
		if inTree(n) && (final[n] == "fail" || final[n] == "incomplete") {
			failed = append(failed, n)
		}
		if inTree(n) && final[n] == "skip" {
			c.Skips = append(c.Skips, n)
		}
	}

	switch {
	case len(tops) == 0 && exit.Code != 0:
		c.Outcome, c.Reason = OutcomeFail, fmt.Sprintf("exit status %d and no test matched %s", exit.Code, run)
	case len(tops) == 0:
		c.Outcome, c.Reason = OutcomeNoTest, fmt.Sprintf("no test matched %s; zero events is not a pass", run)
	case exit.Code != 0:
		c.Outcome, c.Reason = OutcomeFail, fmt.Sprintf("test binary exited with status %d", exit.Code)
	case pkgFail:
		c.Outcome, c.Reason = OutcomeFail, "package-level fail event with exit status 0: event stream and exit status disagree"
	case len(failed) > 0:
		c.Outcome, c.Reason = OutcomeFail, fmt.Sprintf("event stream and exit status disagree: %s ended %s with exit status 0", failed[0], final[failed[0]])
	case len(c.Skips) > 0:
		c.Outcome, c.Reason = OutcomeSkipped, fmt.Sprintf("%d acceptance test(s) skipped, first %s; a skip is not a pass", len(c.Skips), c.Skips[0])
	default:
		for _, t := range tops {
			if final[t] != "pass" {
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
