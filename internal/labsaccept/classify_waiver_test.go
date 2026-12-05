package labsaccept

import (
	"strings"
	"testing"
	"time"
)

var wNow = time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)

const (
	subCfg  = "TestAcceptance/TestSource_Configure_Success"
	subPass = "TestAcceptance/TestSource_Parameters_Success"
	subRead = "TestAcceptance/TestSource_Read_Success"
)

func waiverFor(test string, mut func(*Waiver)) Waivers {
	w := Waiver{Connector: wRepo, SHA: wSHA, Test: test, Reason: "tracked gap", Issue: wIss, Expires: "2027-01-31"}
	if mut != nil {
		mut(&w)
	}
	return Waivers{w}
}

func wctx(ws Waivers) WaiverContext {
	return WaiverContext{Connector: wRepo, SHA: wSHA, SDKVersion: "v0.14.1", Waivers: ws, Now: wNow}
}

// skipStream is a suite where subCfg is skipped and subPass passes.
func skipStream(skipped string) []Event {
	evs := append([]Event{ev("run", "TestAcceptance"), ev("run", subPass), ev("pass", subPass)}, suiteEvents("TestAcceptance")...)
	return append(evs, ev("run", skipped), ev("skip", skipped), ev("pass", "TestAcceptance"))
}

// failStream is a suite where failed fails (so its parent fails and the binary exits 1).
func failStream(failed string) []Event {
	evs := append([]Event{ev("run", "TestAcceptance"), ev("run", subPass), ev("pass", subPass)}, suiteEvents("TestAcceptance")...)
	return append(evs, ev("run", failed), ev("fail", failed), ev("fail", "TestAcceptance"), Event{Action: "fail", Package: "p"})
}

// An SDK version with no cited list refuses a waiver that is waivable in a cited
// version, and says so in the result's reason.
func TestClassifyWaiversUncitedSDK(t *testing.T) {
	for _, sdk := range []string{"v0.13.0", "none", ""} {
		wc := wctx(waiverFor(subCfg, nil))
		wc.SDKVersion = sdk
		got := ClassifyWithWaivers(skipStream(subCfg), Exit{}, acceptRe, wc)
		if got.Outcome != OutcomeSkipped || len(got.Waived) != 0 || !strings.Contains(got.Reason, "no cited acceptance-suite list") {
			t.Errorf("sdk %q: %s (%s) waived %v", sdk, got.Outcome, got.Reason, got.Waived)
		}
	}
}

func TestClassifyWaivers(t *testing.T) {
	cases := []struct {
		name     string
		evs      []Event
		exit     Exit
		ws       Waivers
		want     Outcome
		waived   int
		noteWith string
	}{
		{"skip covered by a waiver is pass-waived", skipStream(subCfg), Exit{}, waiverFor(subCfg, nil), OutcomePassWaived, 1, ""},
		{"no waivers: still skipped", skipStream(subCfg), Exit{}, nil, OutcomeSkipped, 0, ""},
		{"expired waiver leaves it skipped", skipStream(subCfg), Exit{}, waiverFor(subCfg, func(w *Waiver) { w.Expires = "2026-12-03" }), OutcomeSkipped, 0, "expired"},
		{"sha mismatch leaves it skipped", skipStream(subCfg), Exit{}, waiverFor(subCfg, func(w *Waiver) { w.SHA = strings.Repeat("b", 40) }), OutcomeSkipped, 0, "commit"},
		{"waiver for another connector is inert", skipStream(subCfg), Exit{}, waiverFor(subCfg, func(w *Waiver) { w.Connector = "conduitio-labs/conduit-connector-zz" }), OutcomeSkipped, 0, ""},
		{"waiver for a test that did not run leaves the real skip uncovered",
			skipStream(subCfg), Exit{}, waiverFor("TestAcceptance/TestSource_Configure_RequiredParams", nil), OutcomeSkipped, 0, "did not run"},
		{"waiver for a test that did not run, clean suite: pass, waiver flagged unused",
			[]Event{ev("run", "TestAcceptance"), ev("run", subPass), ev("pass", subPass), ev("pass", "TestAcceptance")}, Exit{},
			waiverFor(subCfg, nil), OutcomePass, 0, "did not run"},
		{"denylisted waiver is ignored", skipStream(subRead), Exit{}, waiverFor(subRead, nil), OutcomeSkipped, 0, "never waivable"},
		// The probe: a connector wraps the suite per mode and skips the wrapper. The
		// five denied tests under it never ran, so this must not be pass-waived.
		// The reviewer's probe: the wrapper is named like a waivable test, skipped,
		// and none of the denied tests ran under it.
		{"renamed wrapper skip is not pass-waived", []Event{
			ev("run", "TestAcceptance"), ev("run", subPass), ev("pass", subPass), ev("run", "TestAcceptance/cdc"),
			ev("run", "TestAcceptance/cdc/TestSource_Configure_Success"), ev("skip", "TestAcceptance/cdc/TestSource_Configure_Success"),
			ev("pass", "TestAcceptance/cdc"), ev("pass", "TestAcceptance")}, Exit{},
			waiverFor("TestAcceptance/cdc/TestSource_Configure_Success", nil), OutcomeSkipped, 0, "not a real SDK suite instance"},
		{"wrapper node skip cannot be waived", skipStream("TestAcceptance/cdc"), Exit{}, waiverFor("TestAcceptance/cdc", nil), OutcomeSkipped, 0, "not one of the"},
		{"wrapper node failure stays fail", failStream("TestAcceptance/cdc"), Exit{Code: 1}, waiverFor("TestAcceptance/cdc", nil), OutcomeFail, 0, "not one of the"},
		{"prefix of a waivable name", skipStream("TestAcceptance/TestSource_Configure"), Exit{}, waiverFor("TestAcceptance/TestSource_Configure", nil), OutcomeSkipped, 0, "not one of the"},
		{"case variant of a waivable name", skipStream("TestAcceptance/testsource_configure_success"), Exit{}, waiverFor("TestAcceptance/testsource_configure_success", nil), OutcomeSkipped, 0, "not one of the"},
		{"waiver covers one of two skips", append(skipStream(subCfg), ev("run", "TestAcceptance/TestSource_Other"), ev("skip", "TestAcceptance/TestSource_Other")), Exit{},
			waiverFor(subCfg, nil), OutcomeSkipped, 0, ""},
		{"waived failure with exit status 1", failStream(subCfg), Exit{Code: 1}, waiverFor(subCfg, nil), OutcomePassWaived, 1, ""},
		{"unwaived failure stays fail", failStream(subCfg), Exit{Code: 1}, nil, OutcomeFail, 0, ""},
		{"expired waiver on a failure stays fail", failStream(subCfg), Exit{Code: 1}, waiverFor(subCfg, func(w *Waiver) { w.Expires = "2026-01-01" }), OutcomeFail, 0, "expired"},
		{"denylisted failure stays fail", failStream(subRead), Exit{Code: 1}, waiverFor(subRead, nil), OutcomeFail, 0, "never waivable"},
		{"waiver does not excuse a panic exit status", failStream(subCfg), Exit{Code: 2}, waiverFor(subCfg, nil), OutcomeFail, 0, ""},
		{"waiver does not excuse a timeout-style crash (incomplete)",
			[]Event{ev("run", "TestAcceptance"), ev("run", subPass), ev("pass", subPass), ev("run", subCfg)}, Exit{Code: 1}, waiverFor(subCfg, nil), OutcomeFail, 0, "crash"},
		{"waived failure plus an unwaived failure",
			append(failStream(subCfg)[:5], ev("run", "TestAcceptance/TestSource_Other"), ev("fail", "TestAcceptance/TestSource_Other"), ev("fail", "TestAcceptance"), Event{Action: "fail", Package: "p"}),
			Exit{Code: 1}, waiverFor(subCfg, nil), OutcomeFail, 0, ""},
		{"exit status 1 with only a waived skip is not explained", skipStream(subCfg), Exit{Code: 1}, waiverFor(subCfg, nil), OutcomeFail, 0, ""},
		{"a top-level skip cannot be waived", []Event{ev("run", "TestAcceptance"), ev("skip", "TestAcceptance")}, Exit{}, waiverFor("TestAcceptance", nil), OutcomeSkipped, 0, "subtests only"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyWithWaivers(tc.evs, tc.exit, acceptRe, wctx(tc.ws))
			if got.Outcome != tc.want {
				t.Fatalf("outcome %s (%s), want %s", got.Outcome, got.Reason, tc.want)
			}
			if len(got.Waived) != tc.waived {
				t.Fatalf("waived %v, want %d", got.Waived, tc.waived)
			}
			if tc.noteWith != "" && !strings.Contains(strings.Join(got.WaiverNotes, "|"), tc.noteWith) {
				t.Fatalf("notes %v lack %q", got.WaiverNotes, tc.noteWith)
			}
			if got.Outcome == OutcomePassWaived && got.Waived[0].Issue != wIss {
				t.Fatalf("waived entry lacks its issue: %+v", got.Waived[0])
			}
		})
	}
}
