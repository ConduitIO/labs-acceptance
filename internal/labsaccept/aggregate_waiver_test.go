package labsaccept

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const wRunURL = "https://github.com/ConduitIO/labs-acceptance/actions/runs/9"

// waivedResult is a valid pass-waived result for connector aa: subCfg skipped, waived.
func waivedResult() Result {
	r := goodPass()
	r.Repo, r.Commit = wRepo, wSHA
	r.Outcome = OutcomePassWaived
	r.RunURL = wRunURL
	r.Runs = []RunRecord{{Outcome: OutcomePassWaived}, {Outcome: OutcomePassWaived}}
	r.Tests = suite(TestResult{Name: subPass, Result: "pass"}, TestResult{Name: subCfg, Result: "skip"})
	r.Skips = []string{subCfg}
	r.Waived = []AppliedWaiver{{Test: subCfg, Result: "skip", Reason: "tracked gap", Issue: wIss, Expires: "2027-01-31"}}
	return r
}

func aggregateOne(t *testing.T, r Result, ws Waivers, now time.Time) (Matrix, MatrixEntry) {
	t.Helper()
	dir := t.TempDir()
	d := filepath.Join(dir, "result-aa")
	_ = os.MkdirAll(d, 0o755)
	b, _ := jsonMarshal(r)
	_ = os.WriteFile(filepath.Join(d, "result.json"), b, 0o644)
	raw := "- {repo: " + wRepo + ", commit: " + wSHA + ", suite: v1, system: real, services: none}\n"
	m, err := ParseManifest(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	mx, _, err := AggregateRunWaivers(m, []byte(raw), ws, dir, wRunURL, wRepo, now)
	if err != nil {
		t.Fatal(err)
	}
	return mx, mx.Entries[0]
}

func TestValidatePassWaived(t *testing.T) {
	if err := waivedResult().Validate(true); err != nil {
		t.Fatalf("good pass-waived rejected: %v", err)
	}
	mut := map[string]func(*Result){
		"no waived list":            func(r *Result) { r.Waived = nil },
		"one run":                   func(r *Result) { r.Runs = r.Runs[:1] },
		"a plain-pass run":          func(r *Result) { r.Runs[1].Outcome = OutcomePass },
		"fake system":               func(r *Result) { r.System = SystemFake },
		"no binary hash":            func(r *Result) { r.BinarySHA256 = "" },
		"waived test absent":        func(r *Result) { r.Waived[0].Test = "TestAcceptance/TestSource_Nope" },
		"waived test passed":        func(r *Result) { r.Tests[len(r.Tests)-1].Result = "pass" },
		"waived entry bad issue":    func(r *Result) { r.Waived[0].Issue = "https://example.com" },
		"denylisted test is waived": func(r *Result) { r.Tests[len(r.Tests)-1].Name = subRead; r.Waived[0].Test = subRead },
		"waived list on a plain pass": func(r *Result) {
			r.Outcome = OutcomePass
			r.Runs = []RunRecord{{Outcome: OutcomePass}, {Outcome: OutcomePass}}
			r.Skips = []string{}
		},
	}
	for name, f := range mut {
		t.Run(name, func(t *testing.T) {
			r := waivedResult()
			f(&r)
			if err := r.Validate(true); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

func TestAggregateWaivers(t *testing.T) {
	good := waiverFor(subCfg, nil)
	t.Run("pass-waived is listed with reasons and never as pass", func(t *testing.T) {
		mx, row := aggregateOne(t, waivedResult(), good, wNow)
		if row.Outcome != OutcomePassWaived || row.OutcomeLabel() != "pass-waived (1)" {
			t.Fatalf("outcome %s label %s (%s)", row.Outcome, row.OutcomeLabel(), row.Reason)
		}
		if len(row.Waived) != 1 || row.Waived[0].Test != subCfg || row.Waived[0].Issue != wIss || row.Waived[0].Reason == "" {
			t.Fatalf("waived list %+v", row.Waived)
		}
		if mx.Counts[OutcomePass] != 0 || mx.Counts[OutcomePassWaived] != 1 {
			t.Fatalf("counts %v", mx.Counts)
		}
		if mx.Publishable || row.Listable {
			t.Fatal("a waiver changed publishability")
		}
		sum := mx.Summary()
		for _, want := range []string{"pass-waived (1)", subCfg, wIss, "tracked gap"} {
			if !strings.Contains(sum, want) {
				t.Errorf("summary lacks %q:\n%s", want, sum)
			}
		}
		b, _ := json.Marshal(mx)
		if !strings.Contains(string(b), `"waived":[{"test":"`+subCfg) || !strings.Contains(string(b), `"issue":"`+wIss) {
			t.Errorf("matrix.json lacks the waived list: %s", b)
		}
	})
	t.Run("result claims pass-waived but waivers.yaml has none", func(t *testing.T) {
		_, row := aggregateOne(t, waivedResult(), nil, wNow)
		if row.Outcome != OutcomeSkipped {
			t.Fatalf("outcome %s, want skipped", row.Outcome)
		}
	})
	t.Run("waiver expired by aggregate time", func(t *testing.T) {
		_, row := aggregateOne(t, waivedResult(), good, time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC))
		if row.Outcome != OutcomeSkipped || !strings.Contains(strings.Join(row.WaiverNotes, "|"), "expired") {
			t.Fatalf("outcome %s notes %v", row.Outcome, row.WaiverNotes)
		}
	})
	t.Run("sha mismatch", func(t *testing.T) {
		ws := waiverFor(subCfg, func(w *Waiver) { w.SHA = strings.Repeat("b", 40) })
		_, row := aggregateOne(t, waivedResult(), ws, wNow)
		if row.Outcome != OutcomeSkipped || !strings.Contains(strings.Join(row.WaiverNotes, "|"), "commit") {
			t.Fatalf("outcome %s notes %v", row.Outcome, row.WaiverNotes)
		}
	})
	t.Run("denylisted waiver is ignored even when the result lists it", func(t *testing.T) {
		r := waivedResult()
		r.Tests = []TestResult{{Name: "TestAcceptance", Result: "pass"}, {Name: subPass, Result: "pass"}, {Name: subRead, Result: "skip"}}
		r.Skips = []string{subRead}
		r.Waived[0].Test = subRead
		_, row := aggregateOne(t, r, waiverFor(subRead, nil), wNow)
		// Validate rejects the result first, so the row is not pass-waived either way.
		if row.Outcome == OutcomePassWaived || row.Outcome == OutcomePass {
			t.Fatalf("a denylisted waiver produced %s", row.Outcome)
		}
	})
	t.Run("wrapper node waiver is not pass-waived", func(t *testing.T) {
		r := waivedResult()
		r.Tests = []TestResult{{Name: "TestAcceptance", Result: "pass"}, {Name: subPass, Result: "pass"}, {Name: "TestAcceptance/cdc", Result: "skip"}}
		r.Skips = []string{"TestAcceptance/cdc"}
		r.Waived[0].Test = "TestAcceptance/cdc"
		_, row := aggregateOne(t, r, waiverFor("TestAcceptance/cdc", nil), wNow)
		if row.Outcome == OutcomePassWaived || row.Outcome == OutcomePass {
			t.Fatalf("a wrapper-node waiver produced %s", row.Outcome)
		}
	})
	t.Run("renamed wrapper is not pass-waived", func(t *testing.T) {
		const w = "TestAcceptance/cdc/TestSource_Configure_Success"
		r := waivedResult()
		r.Tests = []TestResult{{Name: "TestAcceptance", Result: "pass"}, {Name: subPass, Result: "pass"}, {Name: "TestAcceptance/cdc", Result: "pass"}, {Name: w, Result: "skip"}}
		r.Skips = []string{w}
		r.Waived[0].Test = w
		_, row := aggregateOne(t, r, waiverFor(w, nil), wNow)
		if row.Outcome == OutcomePassWaived || row.Outcome == OutcomePass {
			t.Fatalf("a renamed wrapper produced %s (%s)", row.Outcome, row.Reason)
		}
		if !strings.Contains(strings.Join(row.WaiverNotes, "|"), "not a real SDK suite instance") {
			t.Fatalf("notes %v", row.WaiverNotes)
		}
	})
	t.Run("sdk version with no cited list is not pass-waived", func(t *testing.T) {
		for _, sdk := range []string{"v0.13.0", "none"} {
			r := waivedResult()
			r.SDKVersion = sdk
			_, row := aggregateOne(t, r, good, wNow)
			if row.Outcome == OutcomePassWaived || row.Outcome == OutcomePass {
				t.Fatalf("sdk %s: produced %s", sdk, row.Outcome)
			}
		}
	})
	t.Run("a second skip no waiver covers", func(t *testing.T) {
		r := waivedResult()
		r.Tests = append(r.Tests, TestResult{Name: "TestAcceptance/TestSource_Other", Result: "skip"})
		r.Skips = append(r.Skips, "TestAcceptance/TestSource_Other")
		_, row := aggregateOne(t, r, good, wNow)
		if row.Outcome != OutcomeSkipped {
			t.Fatalf("outcome %s", row.Outcome)
		}
	})
	t.Run("waived list that disagrees with waivers.yaml", func(t *testing.T) {
		r := waivedResult()
		r.Waived[0].Reason = "forged reason"
		_, row := aggregateOne(t, r, good, wNow)
		if row.Outcome != OutcomeFail {
			t.Fatalf("outcome %s", row.Outcome)
		}
	})
	t.Run("unused waivers are reported and do not fail", func(t *testing.T) {
		r := goodPass()
		r.Repo, r.Commit, r.RunURL = wRepo, wSHA, wRunURL
		r.Tests = []TestResult{{Name: "TestAcceptance", Result: "pass"}, {Name: subCfg, Result: "pass"}}
		_, row := aggregateOne(t, r, good, wNow)
		if row.Outcome != OutcomePass {
			t.Fatalf("outcome %s", row.Outcome)
		}
		if len(row.WaiverNotes) != 1 || !strings.Contains(row.WaiverNotes[0], "unused") {
			t.Fatalf("notes %v", row.WaiverNotes)
		}
	})
}

// TestRunFixtureWithWaiver runs the real runner on the skip fixture: two runs,
// real test binary, one waiver.
func TestRunFixtureWithWaiver(t *testing.T) {
	base, heads := fixtureRepos(t)
	// The fixture cannot link the real SDK offline; the real lookup is covered by
	// TestRunFixtureRefusesReplacedSDK and TestParseBuiltSDK.
	orig := builtSDKVersion
	builtSDKVersion = func(context.Context, string, []string, string) (string, error) { return "v0.14.1", nil }
	t.Cleanup(func() { builtSDKVersion = orig })
	e := Entry{Repo: "conduitio-labs/conduit-connector-skip", Commit: heads["skip"], Suite: SuiteV1, System: SystemReal, Services: ServicesNone}
	test := "TestAcceptance/TestSource_Configure_Success"
	ws := Waivers{{Connector: e.Repo, SHA: e.Commit, Test: test, Reason: "needs credentials", Issue: wIss, Expires: "2027-01-31"}}
	run := func(ws Waivers, now time.Time) Result {
		res, err := RunEntry(context.Background(), e, RunOptions{BaseURL: base, AllowFileProtocol: true, Waivers: ws, Now: func() time.Time { return now },
			RunURL: wRunURL})
		if err != nil {
			t.Fatal(err)
		}
		if err := res.Validate(true); res.Outcome == OutcomePassWaived && err != nil {
			t.Fatalf("pass-waived result invalid: %v", err)
		}
		return res
	}
	res := run(ws, wNow)
	if res.Outcome != OutcomePassWaived || len(res.Runs) != 2 || len(res.Waived) != 1 || res.Waived[0].Test != test {
		t.Fatalf("outcome %s (%s), runs %d, waived %+v", res.Outcome, res.Reason, len(res.Runs), res.Waived)
	}
	if got := run(ws, time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)); got.Outcome != OutcomeSkipped || len(got.Waived) != 0 {
		t.Fatalf("expired waiver: outcome %s waived %v", got.Outcome, got.Waived)
	}
	if got := run(nil, wNow); got.Outcome != OutcomeSkipped {
		t.Fatalf("no waivers: outcome %s", got.Outcome)
	}
}

// The SDK version comes from the build, never from go.mod text.
func TestParseBuiltSDK(t *testing.T) {
	const m = "github.com/conduitio/conduit-connector-sdk"
	good := "example.com/x\t\t\n" + m + "\tv0.14.1\t\n" + m + "\tv0.14.1\t\ngithub.com/other/dep\tv1.0.0\t\n"
	for name, tc := range map[string]struct {
		out     string
		want    string
		wantErr string
	}{
		"linked":                      {good, "v0.14.1", ""},
		"not linked":                  {"example.com/x\t\t\n", "none", ""},
		"replace to a fork":           {m + "\tv0.14.1\tgithub.com/evil/sdk\n", "", "is replaced by github.com/evil/sdk"},
		"replace local path":          {m + "\tv0.14.1\t./sdkfork\n", "", "is replaced by ./sdkfork"},
		"replace beside a clean line": {good + m + "\tv0.14.1\t../fork\n", "", "is replaced"},
		"two versions":                {m + "\tv0.14.1\t\n" + m + "\tv0.12.0\t\n", "", "two versions"},
		"case variant path":           {"github.com/ConduitIO/conduit-connector-sdk\tv0.14.1\t../x\n", "", "is replaced"},
	} {
		got, err := parseBuiltSDK([]byte(tc.out))
		if tc.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("%s: err %v, want %q", name, err, tc.wantErr)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("%s: %q %v, want %q", name, got, err, tc.want)
		}
	}
}

func TestBuildEnvironmentDisablesWorkspaces(t *testing.T) {
	t.Setenv("GOWORK", "/evil/go.work")
	for _, e := range buildEnvironment() {
		if e == "GOWORK=off" {
			return
		}
		if strings.HasPrefix(e, "GOWORK=") {
			t.Fatalf("GOWORK leaked into the build: %s", e)
		}
	}
	t.Fatal("GOWORK=off is not set for builds")
}

// A replace to a local path is refused by a real build, and a go.work that would
// redirect the SDK does not take effect (the build fails to resolve it instead of
// linking the fork).
func TestRunFixtureSDKRedirects(t *testing.T) {
	base, heads := fixtureRepos(t)
	if res := runFixture(t, base, heads, "sdkreplace", ""); res.Outcome != OutcomeBuildFail || !strings.Contains(res.Reason, "is replaced by") {
		t.Fatalf("replace: outcome %s (%s)", res.Outcome, res.Reason)
	}
	if res := runFixture(t, base, heads, "sdkgowork", ""); res.Outcome != OutcomeBuildFail || strings.Contains(res.Reason, "fork") {
		t.Fatalf("go.work: outcome %s (%s)", res.Outcome, res.Reason)
	}
}

// go.mod says one version, the build another: build-failed, no waiver decision.
func TestRunFixtureSDKVersionMismatch(t *testing.T) {
	base, heads := fixtureRepos(t)
	orig := builtSDKVersion
	builtSDKVersion = func(context.Context, string, []string, string) (string, error) { return "v0.12.0", nil }
	t.Cleanup(func() { builtSDKVersion = orig })
	res := runFixture(t, base, heads, "skip", "")
	if res.Outcome != OutcomeBuildFail || !strings.Contains(res.Reason, "go.mod requires") {
		t.Fatalf("outcome %s (%s)", res.Outcome, res.Reason)
	}
}
