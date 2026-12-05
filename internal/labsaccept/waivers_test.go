package labsaccept

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

const (
	wRepo = "conduitio-labs/conduit-connector-aa"
	wTest = "TestAcceptance/TestSource_Configure_Success"
	wIss  = "https://github.com/conduitio-labs/conduit-connector-aa/issues/7"
)

var wSHA = strings.Repeat("a", 40)

// suite is a TestAcceptance instance in which the five denied v0.14.1 tests
// passed, plus the given results.
func suite(extra ...TestResult) []TestResult { return suiteUnder("TestAcceptance", extra...) }

func suiteUnder(parent string, extra ...TestResult) []TestResult {
	out := []TestResult{{Name: "TestAcceptance", Result: "pass"}}
	for _, d := range SDKSuites["v0.14.1"].Denied {
		out = append(out, TestResult{Name: parent + "/" + d.Name, Result: "pass"})
	}
	return append(out, extra...)
}

// suiteEvents is the event stream of the same.
func suiteEvents(parent string) []Event {
	var evs []Event
	for _, d := range SDKSuites["v0.14.1"].Denied {
		evs = append(evs, ev("run", parent+"/"+d.Name), ev("pass", parent+"/"+d.Name))
	}
	return evs
}

// sdkIs resolves every connector to one SDK version, as its go.mod would.
func sdkIs(v string) SDKVersionResolver {
	return func(string, string) (string, error) { return v, nil }
}

func wManifest(t *testing.T) Manifest {
	t.Helper()
	m, err := ParseManifest(strings.NewReader("- {repo: " + wRepo + ", commit: " + wSHA + ", suite: v1, system: real, services: none}\n"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func wYAML(mut func(map[string]string)) string {
	f := map[string]string{"connector": wRepo, "sha": wSHA, "test": wTest, "reason": "needs a feature", "issue": wIss, "expires": "2027-01-31"}
	if mut != nil {
		mut(f)
	}
	var b strings.Builder
	first := true
	for _, k := range []string{"connector", "sha", "test", "reason", "issue", "expires", "extra"} {
		v, ok := f[k]
		if !ok {
			continue
		}
		if first {
			b.WriteString("- ")
			first = false
		} else {
			b.WriteString("  ")
		}
		b.WriteString(k + ": " + v + "\n")
	}
	return b.String()
}

func TestParseWaiversSchema(t *testing.T) {
	m := wManifest(t)
	if ws, err := ParseWaivers(strings.NewReader(wYAML(nil)), m, sdkIs("v0.14.1")); err != nil || len(ws) != 1 || ws[0].Line != 1 {
		t.Fatalf("good waiver: %v %v", ws, err)
	}
	if ws, err := ParseWaivers(strings.NewReader("[]\n"), m, sdkIs("v0.14.1")); err != nil || len(ws) != 0 {
		t.Fatalf("empty list: %v %v", ws, err)
	}
	bad := map[string]func(map[string]string){
		"unknown field":               func(f map[string]string) { f["extra"] = "1" },
		"sha is not the manifest pin": func(f map[string]string) { f["sha"] = strings.Repeat("b", 40) },
		"sha is a branch":             func(f map[string]string) { f["sha"] = "main" },
		"connector not in manifest":   func(f map[string]string) { f["connector"] = "conduitio-labs/conduit-connector-zz" },
		"test is a regexp":            func(f map[string]string) { f["test"] = "'TestAcceptance/.*'" },
		"top-level test":              func(f map[string]string) { f["test"] = "TestAcceptance" },
		"denylisted test":             func(f map[string]string) { f["test"] = "TestAcceptance/TestSource_Open_ResumeAtPositionCDC" },
		"issue is not an issue url":   func(f map[string]string) { f["issue"] = "https://example.com/1" },
		"empty reason":                func(f map[string]string) { f["reason"] = "''" },
		"expires is not a date":       func(f map[string]string) { f["expires"] = "soon" },
		"missing issue":               func(f map[string]string) { delete(f, "issue") },
	}
	for name, mut := range bad {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseWaivers(strings.NewReader(wYAML(mut)), m, sdkIs("v0.14.1")); err == nil {
				t.Fatal("accepted")
			}
		})
	}
	if _, err := ParseWaivers(strings.NewReader(wYAML(nil)+wYAML(nil)), m, sdkIs("v0.14.1")); err == nil {
		t.Error("accepted a duplicate waiver")
	}
}

func TestCheckWaiverDates(t *testing.T) {
	ws, err := ParseWaivers(strings.NewReader(wYAML(func(f map[string]string) { f["expires"] = "2027-03-01" })), wManifest(t), sdkIs("v0.14.1"))
	if err != nil {
		t.Fatal(err)
	}
	day := func(s string) time.Time { d, _ := time.Parse("2006-01-02", s); return d.Add(15 * time.Hour) }
	// 2026-12-01 + 90 days = 2027-03-01: allowed to the day.
	if err := CheckWaiverDates(ws, []time.Time{day("2026-12-01")}); err != nil {
		t.Errorf("exactly 90 days rejected: %v", err)
	}
	if err := CheckWaiverDates(ws, []time.Time{day("2026-12-02")}); err != nil {
		t.Errorf("89 days rejected: %v", err)
	}
	if err := CheckWaiverDates(ws, []time.Time{day("2026-11-30")}); err == nil {
		t.Error("accepted a waiver that outlives the 90-day cap")
	}
	if err := CheckWaiverDates(ws, nil); err == nil {
		t.Error("accepted a missing commit date")
	}
}

// TestWaiverCommitDatesFromGit checks the git plumbing end to end: an entry's
// date is the latest commit touching its lines, so editing it restarts the clock.
func TestWaiverCommitDatesFromGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	git := func(date string, args ...string) {
		c := exec.Command("git", args...)
		c.Dir = dir
		c.Env = append(os.Environ(), "GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date, "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "GIT_CONFIG_GLOBAL=/dev/null")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	file := filepath.Join(dir, "waivers.yaml")
	second := strings.Replace(wYAML(func(f map[string]string) { f["test"] = "TestAcceptance/TestSource_Configure_RequiredParams" }), "2027-01-31", "2027-02-01", 1)
	if err := os.WriteFile(file, []byte(wYAML(nil)+second), 0o644); err != nil {
		t.Fatal(err)
	}
	git("2026-10-01T12:00:00Z", "init", "-q")
	git("2026-10-01T12:00:00Z", "add", ".")
	git("2026-10-01T12:00:00Z", "commit", "-q", "-m", "one")
	// Renew the second entry only.
	b, _ := os.ReadFile(file)
	if err := os.WriteFile(file, []byte(strings.Replace(string(b), "2027-02-01", "2027-02-02", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	git("2026-12-01T12:00:00Z", "commit", "-q", "-am", "renew")
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	ws, err := ParseWaivers(strings.NewReader(string(mustRead(t, file))), nil, sdkIs("v0.14.1"))
	if err != nil {
		t.Fatal(err)
	}
	dates, err := WaiverCommitDates("waivers.yaml", ws, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if got := dates[0].Format("2006-01-02"); got != "2026-10-01" {
		t.Errorf("first entry dated %s, want the original commit 2026-10-01", got)
	}
	if got := dates[1].Format("2006-01-02"); got != "2026-12-01" {
		t.Errorf("renewed entry dated %s, want the renewal commit 2026-12-01", got)
	}
	// The first entry (2026-10-01 + 90d = 2026-12-30) expires 2027-01-31: over the cap.
	if err := CheckWaiverDates(ws, dates); err == nil {
		t.Error("an entry whose expiry is more than 90 days after its commit passed the cap")
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestEvaluateWaivers(t *testing.T) {
	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	mk := func(mut func(*Waiver)) Waivers {
		w := Waiver{Connector: wRepo, SHA: wSHA, Test: wTest, Reason: "r", Issue: wIss, Expires: "2027-01-31"}
		if mut != nil {
			mut(&w)
		}
		return Waivers{w}
	}
	skipTests := suite(TestResult{Name: wTest, Result: "skip"})
	cases := []struct {
		name  string
		ws    Waivers
		sha   string
		tests []TestResult
		apply bool
		note  string
	}{
		{"exact match applies", mk(nil), wSHA, skipTests, true, ""},
		{"waives a failure too", mk(nil), wSHA, suite(TestResult{Name: wTest, Result: "fail"}), true, ""},
		{"expired", mk(func(w *Waiver) { w.Expires = "2026-12-03" }), wSHA, skipTests, false, "expired"},
		{"last day still applies", mk(func(w *Waiver) { w.Expires = "2026-12-04" }), wSHA, skipTests, true, ""},
		{"sha mismatch", mk(nil), strings.Repeat("b", 40), skipTests, false, "commit"},
		{"different test", mk(func(w *Waiver) { w.Test = "TestAcceptance/TestSource_Configure_RequiredParams" }), wSHA, skipTests, false, "did not run"},
		{"test did not run", mk(nil), wSHA, suite(), false, "did not run"},
		{"test passed", mk(nil), wSHA, suite(TestResult{Name: wTest, Result: "pass"}), false, "passed"},
		{"crash is never waivable", mk(nil), wSHA, suite(TestResult{Name: wTest, Result: "incomplete"}), false, "crash"},
		{"denylisted", mk(func(w *Waiver) { w.Test = "TestAcceptance/TestSource_Read_Success" }), wSHA, suite(TestResult{Name: "TestAcceptance/TestSource_Read_Success", Result: "skip"}), false, "never waivable"},
		{"wrapper node", mk(func(w *Waiver) { w.Test = "TestAcceptance/cdc" }), wSHA, suite(TestResult{Name: "TestAcceptance/cdc", Result: "skip"}), false, "not one of the"},
		{"prefix of a waivable name", mk(func(w *Waiver) { w.Test = "TestAcceptance/TestSource_Configure" }), wSHA, suite(TestResult{Name: "TestAcceptance/TestSource_Configure", Result: "skip"}), false, "not one of the"},
		{"case variant", mk(func(w *Waiver) { w.Test = "TestAcceptance/testsource_configure_success" }), wSHA, suite(TestResult{Name: "TestAcceptance/testsource_configure_success", Result: "skip"}), false, "not one of the"},
		// The renamed-wrapper probe: the connector names its per-mode wrapper like a
		// waivable test and skips it, so no integrity test ran in that mode.
		{"renamed wrapper", mk(func(w *Waiver) { w.Test = "TestAcceptance/cdc/TestSource_Configure_Success" }), wSHA,
			suite(TestResult{Name: "TestAcceptance/cdc", Result: "pass"}, TestResult{Name: "TestAcceptance/cdc/TestSource_Configure_Success", Result: "skip"}), false, "not a real SDK suite instance"},
		{"sibling integrity test failed", mk(nil), wSHA, append(suite(TestResult{Name: wTest, Result: "skip"}), TestResult{Name: "TestAcceptance/TestSource_Read_Timeout", Result: "fail"}), false, "TestSource_Read_Timeout"},
		{"real suite instance under a mode wrapper", mk(func(w *Waiver) { w.Test = "TestAcceptance/cdc/TestSource_Configure_Success" }), wSHA,
			suiteUnder("TestAcceptance/cdc", TestResult{Name: "TestAcceptance/cdc/TestSource_Configure_Success", Result: "skip"}), true, ""},
		{"another connector's waiver is not reported", mk(func(w *Waiver) { w.Connector = "conduitio-labs/conduit-connector-zz" }), wSHA, skipTests, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev := EvaluateWaivers(tc.ws, wRepo, tc.sha, "v0.14.1", tc.tests, now)
			if _, ok := ev.Applied[firstTest(tc.ws)]; ok != tc.apply {
				t.Fatalf("applied=%v, want %v (notes %v)", ok, tc.apply, ev.Notes)
			}
			if tc.note != "" {
				if len(ev.Notes) != 1 || !strings.Contains(ev.Notes[0], tc.note) {
					t.Fatalf("notes %v, want one containing %q", ev.Notes, tc.note)
				}
			} else if len(ev.Notes) != 0 {
				t.Fatalf("unexpected notes %v", ev.Notes)
			}
		})
	}
}

func firstTest(ws Waivers) string { return ws[0].Test }

// A waiver is refused, by the evaluator, for every SDK version without a cited list.
func TestEvaluateWaiversUnknownSDK(t *testing.T) {
	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	ws := Waivers{{Connector: wRepo, SHA: wSHA, Test: wTest, Reason: "r", Issue: wIss, Expires: "2027-01-31"}}
	for _, sdk := range []string{"v0.13.0", "v0.99.0", "none", ""} {
		ev := EvaluateWaivers(ws, wRepo, wSHA, sdk, []TestResult{{Name: wTest, Result: "skip"}}, now)
		if len(ev.Applied) != 0 || len(ev.Notes) != 1 || !strings.Contains(ev.Notes[0], "no cited acceptance-suite list") {
			t.Errorf("sdk %q: applied %v notes %v", sdk, ev.Applied, ev.Notes)
		}
	}
}

// Lint refuses a waiver whose SDK version has no cited list, whose go.mod
// cannot be read, or when nothing can read it; and a wrapper node.
func TestParseWaiversSDKVersionLint(t *testing.T) {
	m := wManifest(t)
	bad := map[string]struct {
		yaml    string
		resolve SDKVersionResolver
		want    string
	}{
		"uncited sdk":    {wYAML(nil), sdkIs("v0.13.0"), "no cited acceptance-suite list"},
		"sdk none":       {wYAML(nil), sdkIs("none"), "no cited acceptance-suite list"},
		"unreadable":     {wYAML(nil), func(string, string) (string, error) { return "", os.ErrNotExist }, "cannot read the connector's SDK version"},
		"no resolver":    {wYAML(nil), nil, "cannot read the connector's SDK version"},
		"wrapper node":   {wYAML(func(f map[string]string) { f["test"] = "TestAcceptance/cdc" }), sdkIs("v0.14.1"), "not one of the"},
		"prefix":         {wYAML(func(f map[string]string) { f["test"] = "TestAcceptance/TestSource_Configure" }), sdkIs("v0.12.0"), "not one of the"},
		"case variant":   {wYAML(func(f map[string]string) { f["test"] = "TestAcceptance/testsource_configure_success" }), sdkIs("v0.14.1"), "not one of the"},
		"denied (v0.12)": {wYAML(func(f map[string]string) { f["test"] = "TestAcceptance/TestSource_Read_Success" }), sdkIs("v0.12.0"), "never waivable"},
		"denied (v0.14)": {wYAML(func(f map[string]string) { f["test"] = "TestAcceptance/TestSource_Open_ResumeAtPositionCDC" }), sdkIs("v0.14.1"), "never waivable"},
	}
	for name, tc := range bad {
		t.Run(name, func(t *testing.T) {
			_, err := ParseWaivers(strings.NewReader(tc.yaml), m, tc.resolve)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want one containing %q", err, tc.want)
			}
		})
	}
	for _, v := range []string{"v0.12.0", "v0.14.1"} {
		if _, err := ParseWaivers(strings.NewReader(wYAML(nil)), m, sdkIs(v)); err != nil {
			t.Errorf("sdk %s: %v", v, err)
		}
	}
}

// TestClassifyWaiversProperty: whatever waivers are offered, waivers never turn
// a run that Classify rejects into a pass, a waived outcome needs exit 0 or 1,
// and a pass-waived run has no uncovered skip.
func TestClassifyWaiversProperty(t *testing.T) {
	names := []string{"TestAcceptance/cdc", "TestAcceptance", "TestAcceptance/TestSource_Configure_Success", "TestAcceptance/TestDestination_Configure_Success", "TestAcceptance/TestSource_Read_Success", "TestOther"}
	actions := []string{"run", "pass", "fail", "skip"}
	eventGen := rapid.Custom(func(t *rapid.T) Event {
		return Event{Action: rapid.SampledFrom(actions).Draw(t, "action"), Package: "p", Test: rapid.SampledFrom(names).Draw(t, "test")}
	})
	waiverGen := rapid.Custom(func(t *rapid.T) Waiver {
		return Waiver{Connector: wRepo, SHA: wSHA, Test: rapid.SampledFrom(names).Draw(t, "wtest"), Reason: "r", Issue: wIss, Expires: "2027-01-31"}
	})
	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	rapid.Check(t, func(t *rapid.T) {
		evs := rapid.SliceOfN(eventGen, 0, 30).Draw(t, "events")
		exit := Exit{Code: rapid.SampledFrom([]int{0, 0, 1, 2}).Draw(t, "code")}
		ws := Waivers(rapid.SliceOfN(waiverGen, 0, 4).Draw(t, "waivers"))
		plain := Classify(evs, exit, acceptRe)
		got := ClassifyWithWaivers(evs, exit, acceptRe, WaiverContext{Connector: wRepo, SHA: wSHA, SDKVersion: "v0.14.1", Waivers: ws, Now: now})
		if got.Outcome == OutcomePass && plain.Outcome != OutcomePass {
			t.Fatalf("waivers produced a plain pass from %s", plain.Outcome)
		}
		if plain.Outcome == OutcomePass && got.Outcome != OutcomePass {
			t.Fatalf("waivers changed a clean pass into %s", got.Outcome)
		}
		if got.Outcome == OutcomePassWaived {
			if exit.Code > 1 {
				t.Fatalf("pass-waived with exit status %d", exit.Code)
			}
			if len(got.Waived) == 0 {
				t.Fatal("pass-waived without a waived test")
			}
			for _, w := range got.Waived {
				if ok, _ := CheckWaivable("v0.14.1", w.Test); !ok {
					t.Fatalf("unwaivable test %s waived", w.Test)
				}
			}
		}
	})
}

// TestRepoWaiversFileIsValid keeps the committed waivers.yaml parseable against
// the committed manifest; CI also runs lint-waivers for the date cap.
func TestRepoWaiversFileIsValid(t *testing.T) {
	m, err := LoadManifest("../../manifest.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LoadWaivers("../../waivers.yaml", m, sdkIs("v0.14.1")); err != nil {
		t.Fatal(err)
	}
}
