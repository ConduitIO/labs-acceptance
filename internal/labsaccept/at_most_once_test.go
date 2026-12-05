package labsaccept

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

const (
	tSnap    = "TestAcceptance/TestSource_Open_ResumeAtPositionSnapshot"
	tCDC     = "TestAcceptance/TestSource_Open_ResumeAtPositionCDC"
	tRead    = "TestAcceptance/TestSource_Read_Success"
	tTimeout = "TestAcceptance/TestSource_Read_Timeout"
	tWrite   = "TestAcceptance/TestDestination_Write_Success"
)

var inherentThree = []string{tSnap, tCDC, tRead}

// amoStream is the event stream of the nats-pubsub shape: waivable tests pass,
// every denied test passes except the ones in skipped, which are skipped.
func amoStream(skipped ...string) []Event {
	skip := map[string]bool{}
	for _, s := range skipped {
		skip[s] = true
	}
	evs := []Event{ev("run", "TestAcceptance"), ev("run", subPass), ev("pass", subPass)}
	for _, d := range SDKSuites["v0.12.0"].Denied {
		n := "TestAcceptance/" + d.Name
		evs = append(evs, ev("run", n))
		if skip[n] {
			evs = append(evs, ev("skip", n))
		} else {
			evs = append(evs, ev("pass", n))
		}
	}
	return append(evs, ev("pass", "TestAcceptance"))
}

func amoCtx(sdk string, ws Waivers) WaiverContext {
	return WaiverContext{Connector: wRepo, SHA: wSHA, SDKVersion: sdk, Waivers: ws, Now: wNow, Delivery: DeliveryAtMostOnce}
}

func TestClassifyAtMostOnce(t *testing.T) {
	failing := func(test string) []Event {
		return append(amoStream(inherentThree...), ev("run", test), ev("fail", test), ev("fail", "TestAcceptance"), Event{Action: "fail", Package: "p"})
	}
	cases := []struct {
		name     string
		evs      []Event
		exit     Exit
		sdk      string
		ws       Waivers
		want     Outcome
		reasonIn string
	}{
		{"the three inherent skips are at-most-once", amoStream(inherentThree...), Exit{}, "v0.12.0", nil, OutcomeAtMostOnce, "inherent to at-most-once"},
		{"same at the other cited SDK", amoStream(inherentThree...), Exit{}, "v0.14.1", nil, OutcomeAtMostOnce, ""},
		{"a subset of the inherent skips", amoStream(tSnap, tCDC), Exit{}, "v0.12.0", nil, OutcomeAtMostOnce, ""},
		{"no skip at all is still not pass", amoStream(), Exit{}, "v0.12.0", nil, OutcomeAtMostOnce, "not pass"},
		{"extra failure: Read_Timeout fails", failing(tTimeout), Exit{Code: 1}, "v0.12.0", nil, OutcomeFail, ""},
		{"extra failure: Write_Success fails", failing(tWrite), Exit{Code: 1}, "v0.12.0", nil, OutcomeFail, ""},
		{"extra failure: a waivable test fails", failing(subCfg), Exit{Code: 1}, "v0.12.0", nil, OutcomeFail, ""},
		{"a bad exit status is never explained", amoStream(inherentThree...), Exit{Code: 1}, "v0.12.0", nil, OutcomeFail, ""},
		{"a panic exit status", amoStream(inherentThree...), Exit{Code: 2}, "v0.12.0", nil, OutcomeFail, ""},
		{"Read_Timeout skipped is not inherent", amoStream(tRead, tTimeout), Exit{}, "v0.12.0", nil, OutcomeSkipped, "Read_Timeout is not inherent"},
		{"Write_Success skipped is not inherent", amoStream(tSnap, tWrite), Exit{}, "v0.12.0", nil, OutcomeSkipped, "TestDestination_Write_Success is not inherent"},
		{"a non-SDK skip is not inherent", append(amoStream(inherentThree...)[:len(amoStream(inherentThree...))-1], ev("run", "TestAcceptance/TestOther"), ev("skip", "TestAcceptance/TestOther"), ev("pass", "TestAcceptance")),
			Exit{}, "v0.12.0", nil, OutcomeSkipped, "is not inherent"},
		{"an SDK version with no cited list", amoStream(inherentThree...), Exit{}, "v0.13.0", nil, OutcomeSkipped, "no cited acceptance-suite list"},
		{"no SDK version", amoStream(inherentThree...), Exit{}, "", nil, OutcomeSkipped, "no cited acceptance-suite list"},
		{"a wrapper node is not a direct subtest", []Event{
			ev("run", "TestAcceptance"), ev("run", subPass), ev("pass", subPass), ev("run", "TestAcceptance/cdc"),
			ev("run", "TestAcceptance/cdc/TestSource_Read_Success"), ev("skip", "TestAcceptance/cdc/TestSource_Read_Success"),
			ev("pass", "TestAcceptance/cdc"), ev("pass", "TestAcceptance")}, Exit{}, "v0.12.0", nil, OutcomeSkipped, "not a direct subtest"},
		{"a skip with the integrity tests never run", []Event{
			ev("run", "TestAcceptance"), ev("run", subPass), ev("pass", subPass),
			ev("run", tRead), ev("skip", tRead), ev("pass", "TestAcceptance")}, Exit{}, "v0.12.0", nil, OutcomeSkipped, "did not pass"},
		{"no acceptance test at all", nil, Exit{}, "v0.12.0", nil, OutcomeNoTest, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyWithWaivers(tc.evs, tc.exit, acceptRe, amoCtx(tc.sdk, tc.ws))
			if got.Outcome != tc.want {
				t.Fatalf("outcome %s (%s), want %s", got.Outcome, got.Reason, tc.want)
			}
			if !strings.Contains(got.Reason, tc.reasonIn) {
				t.Fatalf("reason %q lacks %q", got.Reason, tc.reasonIn)
			}
			if got.Outcome == OutcomePass || got.Outcome == OutcomePassWaived {
				t.Fatalf("an at-most-once entry got %s", got.Outcome)
			}
		})
	}
}

// Without the manifest field the same skips are not at-most-once: they are
// plain skips, and the classifier is exactly what it was.
func TestClassifyInherentSkipsWithoutDeliveryStayNonPass(t *testing.T) {
	for _, sdk := range []string{"v0.12.0", "v0.14.1"} {
		wc := amoCtx(sdk, nil)
		wc.Delivery = ""
		got := ClassifyWithWaivers(amoStream(inherentThree...), Exit{}, acceptRe, wc)
		if got.Outcome != OutcomeSkipped || len(got.Skips) != 3 {
			t.Fatalf("%s: %s (%s)", sdk, got.Outcome, got.Reason)
		}
		if got := Classify(amoStream(inherentThree...), Exit{}, acceptRe); got.Outcome != OutcomeSkipped {
			t.Fatalf("Classify: %s", got.Outcome)
		}
	}
}

// The field cannot turn a waiver into a pass. A waiver needs a whole SDK suite
// instance (every sibling denied test passed), which an entry that skips the
// inherent tests is not, so waivers do not combine with the inherent skips: the
// run is skipped, never pass, pass-waived or at-most-once. When nothing
// inherent is skipped, a waived outcome is at-most-once, never pass-waived.
func TestClassifyAtMostOnceWaivers(t *testing.T) {
	waivedSkip := func(skipped ...string) []Event {
		evs := amoStream(skipped...)
		return append(evs[:len(evs)-1], ev("run", subCfg), ev("skip", subCfg), ev("pass", "TestAcceptance"))
	}
	waivedFail := func() []Event {
		evs := amoStream()
		return append(evs[:len(evs)-1], ev("run", subCfg), ev("fail", subCfg), ev("fail", "TestAcceptance"), Event{Action: "fail", Package: "p"})
	}
	t.Run("a waiver beside the inherent skips is inert: skipped", func(t *testing.T) {
		got := ClassifyWithWaivers(waivedSkip(inherentThree...), Exit{}, acceptRe, amoCtx("v0.12.0", waiverFor(subCfg, nil)))
		if got.Outcome != OutcomeSkipped || len(got.Waived) != 0 || !strings.Contains(strings.Join(got.WaiverNotes, "|"), "not a real SDK suite instance") {
			t.Fatalf("%s (%s) waived %v notes %v", got.Outcome, got.Reason, got.Waived, got.WaiverNotes)
		}
	})
	t.Run("waived skip with nothing inherent skipped is at-most-once, not pass-waived", func(t *testing.T) {
		got := ClassifyWithWaivers(waivedSkip(), Exit{}, acceptRe, amoCtx("v0.12.0", waiverFor(subCfg, nil)))
		if got.Outcome != OutcomeAtMostOnce || len(got.Waived) != 1 || got.Waived[0].Test != subCfg {
			t.Fatalf("%s (%s) waived %v", got.Outcome, got.Reason, got.Waived)
		}
		wc := amoCtx("v0.12.0", waiverFor(subCfg, nil))
		wc.Delivery = ""
		if plain := ClassifyWithWaivers(waivedSkip(), Exit{}, acceptRe, wc); plain.Outcome != OutcomePassWaived {
			t.Fatalf("without the field the same run is %s", plain.Outcome)
		}
	})
	t.Run("waiver for an inherent test is refused and the skip stays inherent", func(t *testing.T) {
		got := ClassifyWithWaivers(amoStream(inherentThree...), Exit{}, acceptRe, amoCtx("v0.12.0", waiverFor(tRead, nil)))
		if got.Outcome != OutcomeAtMostOnce || len(got.Waived) != 0 || !strings.Contains(strings.Join(got.WaiverNotes, "|"), "never waivable") {
			t.Fatalf("%s waived %v notes %v", got.Outcome, got.Waived, got.WaiverNotes)
		}
	})
	t.Run("waived failure with exit 1 and nothing inherent skipped is at-most-once", func(t *testing.T) {
		got := ClassifyWithWaivers(waivedFail(), Exit{Code: 1}, acceptRe, amoCtx("v0.12.0", waiverFor(subCfg, nil)))
		if got.Outcome != OutcomeAtMostOnce || len(got.Waived) != 1 {
			t.Fatalf("%s (%s)", got.Outcome, got.Reason)
		}
	})
	t.Run("an unwaived failure is fail", func(t *testing.T) {
		got := ClassifyWithWaivers(waivedFail(), Exit{Code: 1}, acceptRe, amoCtx("v0.12.0", nil))
		if got.Outcome != OutcomeFail {
			t.Fatalf("%s", got.Outcome)
		}
	})
}

// Property: whatever mix of passes and skips a run reports, an at-most-once
// entry never gets pass or pass-waived, and it is at-most-once only when every
// skip is one of the three inherent tests.
func TestClassifyAtMostOnceProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		names := []string{tSnap, tCDC, tRead, tTimeout, tWrite, subCfg, subPass}
		var skipped []string
		for _, n := range names {
			if rapid.Bool().Draw(t, n) {
				skipped = append(skipped, n)
			}
		}
		evs := []Event{ev("run", "TestAcceptance")}
		for _, n := range names {
			evs = append(evs, ev("run", n))
			res := "pass"
			for _, s := range skipped {
				if s == n {
					res = "skip"
				}
			}
			evs = append(evs, ev(res, n))
		}
		evs = append(evs, ev("pass", "TestAcceptance"))
		sdk := rapid.SampledFrom([]string{"v0.12.0", "v0.14.1", "v0.13.0", ""}).Draw(t, "sdk")
		got := ClassifyWithWaivers(evs, Exit{}, acceptRe, amoCtx(sdk, nil))
		if got.Outcome == OutcomePass || got.Outcome == OutcomePassWaived {
			t.Fatalf("at-most-once entry got %s", got.Outcome)
		}
		// With no skip nothing depends on the cited list, so a declared entry is
		// at-most-once on any SDK. With skips, they must all be the three inherent
		// tests and the SDK version must have a cited list.
		cited := sdk == "v0.12.0" || sdk == "v0.14.1"
		onlyInherent := len(skipped) == 0 || cited
		for _, s := range skipped {
			if s != tSnap && s != tCDC && s != tRead {
				onlyInherent = false
			}
		}
		if (got.Outcome == OutcomeAtMostOnce) != onlyInherent {
			t.Fatalf("skipped %v sdk %q: outcome %s", skipped, sdk, got.Outcome)
		}
	})
}

func TestInherentSetIsCited(t *testing.T) {
	for v, s := range SDKSuites {
		var inherent []string
		for _, d := range s.Denied {
			if d.AtMostOnce != "" {
				inherent = append(inherent, d.Name)
				if !strings.Contains(d.AtMostOnce, "acceptance_testing.go:") {
					t.Errorf("%s %s: AtMostOnce has no file:line cite", v, d.Name)
				}
			}
		}
		want := "TestSource_Open_ResumeAtPositionSnapshot TestSource_Open_ResumeAtPositionCDC TestSource_Read_Success"
		if strings.Join(inherent, " ") != want {
			t.Errorf("%s: inherent set is %v", v, inherent)
		}
		// Inherent is not waivable: the denylist still refuses every one of them.
		for _, n := range inherent {
			if ok, _ := CheckWaivable(v, "TestAcceptance/"+n); ok {
				t.Errorf("%s: %s became waivable", v, n)
			}
		}
	}
}

func TestManifestDelivery(t *testing.T) {
	const alt = "https://github.com/ConduitIO/conduit-connector-jetstream"
	ok := goodEntry + "  delivery: at-most-once\n  delivery_alternative: " + alt + "\n"
	m, err := ParseManifest(strings.NewReader(ok))
	if err != nil || m[0].Delivery != DeliveryAtMostOnce || m[0].DeliveryAlternative != alt {
		t.Fatalf("good at-most-once entry: %v %+v", err, m)
	}
	for name, doc := range map[string]string{
		"unknown delivery":             goodEntry + "  delivery: exactly-once\n  delivery_alternative: " + alt + "\n",
		"at-most-once, no alternative": goodEntry + "  delivery: at-most-once\n",
		"alternative on another host":  goodEntry + "  delivery: at-most-once\n  delivery_alternative: https://example.com/x\n",
		"alternative without delivery": goodEntry + "  delivery_alternative: " + alt + "\n",
	} {
		if _, err := ParseManifest(strings.NewReader(doc)); err == nil {
			t.Errorf("%s: expected a lint error", name)
		}
	}
}

const amoManifest = "- {repo: " + wRepo + ", commit: " + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" + ", suite: v1, system: real, services: none" +
	", delivery: at-most-once, delivery_alternative: \"https://github.com/ConduitIO/conduit-connector-jetstream\"}\n"

// amoResult is a valid at-most-once result: the three inherent skips.
func amoResult() Result {
	r := goodPass()
	r.Repo, r.Commit, r.RunURL = wRepo, wSHA, wRunURL
	r.Outcome = OutcomeAtMostOnce
	r.SDKVersion = "v0.12.0"
	r.Runs = []RunRecord{{Outcome: OutcomeAtMostOnce}, {Outcome: OutcomeAtMostOnce}}
	r.Tests = []TestResult{{Name: "TestAcceptance", Result: "pass"}, {Name: subPass, Result: "pass"}}
	for _, d := range SDKSuites["v0.12.0"].Denied {
		res := "pass"
		if d.AtMostOnce != "" {
			res = "skip"
			r.Skips = append(r.Skips, "TestAcceptance/"+d.Name)
		}
		r.Tests = append(r.Tests, TestResult{Name: "TestAcceptance/" + d.Name, Result: res})
	}
	return r
}

func TestValidateAtMostOnce(t *testing.T) {
	if err := amoResult().Validate(true); err != nil {
		t.Fatalf("good at-most-once rejected: %v", err)
	}
	for name, mut := range map[string]func(*Result){
		"one run":          func(r *Result) { r.Runs = r.Runs[:1] },
		"a plain-pass run": func(r *Result) { r.Runs[1].Outcome = OutcomePass },
		"fake system":      func(r *Result) { r.System = SystemFake },
		"no binary hash":   func(r *Result) { r.BinarySHA256 = "" },
		"fake indicators":  func(r *Result) { r.FakeIndicators = []string{"x"} },
		"waived on a pass": func(r *Result) { r.Outcome = OutcomePass; r.Waived = []AppliedWaiver{{Test: subCfg}} },
	} {
		r := amoResult()
		mut(&r)
		if err := r.Validate(true); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestAggregateAtMostOnce(t *testing.T) {
	agg := func(t *testing.T, manifest string, r Result) MatrixEntry {
		t.Helper()
		dir := t.TempDir()
		writeResult(t, dir, "result-aa", r)
		m, err := ParseManifest(strings.NewReader(manifest))
		if err != nil {
			t.Fatal(err)
		}
		mx, _, err := AggregateRunWaivers(m, []byte(manifest), nil, dir, wRunURL, wRepo, wNow)
		if err != nil {
			t.Fatal(err)
		}
		if mx.Publishable || mx.Entries[0].Listable {
			t.Fatal("an at-most-once entry became listable")
		}
		return mx.Entries[0]
	}
	manifest := strings.ReplaceAll(amoManifest, strings.Repeat("a", 40), wSHA)

	t.Run("category result with its label", func(t *testing.T) {
		row := agg(t, manifest, amoResult())
		if row.Outcome != OutcomeAtMostOnce || row.OutcomeLabel() != "at-most-once" || row.Delivery != DeliveryAtMostOnce {
			t.Fatalf("%s (%s)", row.Outcome, row.Reason)
		}
		if !strings.Contains(row.DeliveryNote, AtMostOnceLabel) || !strings.Contains(row.DeliveryNote, "conduit-connector-jetstream") {
			t.Fatalf("note %q", row.DeliveryNote)
		}
	})
	t.Run("a pass claimed for an at-most-once entry is re-derived, never shown as pass", func(t *testing.T) {
		r := amoResult()
		r.Outcome = OutcomePass
		r.Runs = []RunRecord{{Outcome: OutcomePass}, {Outcome: OutcomePass}}
		r.Skips = []string{}
		if row := agg(t, manifest, r); row.Outcome != OutcomeAtMostOnce {
			t.Fatalf("%s (%s)", row.Outcome, row.Reason)
		}
	})
	t.Run("the result cannot claim the category for an entry without the field", func(t *testing.T) {
		plain := "- {repo: " + wRepo + ", commit: " + wSHA + ", suite: v1, system: real, services: none}\n"
		row := agg(t, plain, amoResult())
		if row.Outcome != OutcomeFail || row.Delivery != "" || row.DeliveryNote != "" {
			t.Fatalf("%s (%s)", row.Outcome, row.Reason)
		}
	})
	t.Run("a skip outside the inherent set is skipped", func(t *testing.T) {
		r := amoResult()
		for i := range r.Tests {
			if r.Tests[i].Name == tTimeout {
				r.Tests[i].Result = "skip"
			}
		}
		if row := agg(t, manifest, r); row.Outcome != OutcomeSkipped {
			t.Fatalf("%s (%s)", row.Outcome, row.Reason)
		}
	})
	t.Run("an extra failure is fail", func(t *testing.T) {
		r := amoResult()
		for i := range r.Tests {
			if r.Tests[i].Name == tWrite {
				r.Tests[i].Result = "fail"
			}
			if r.Tests[i].Name == "TestAcceptance" {
				r.Tests[i].Result = "fail"
			}
		}
		r.Runs = []RunRecord{{Outcome: OutcomeAtMostOnce, ExitCode: 1}, {Outcome: OutcomeAtMostOnce, ExitCode: 1}}
		if row := agg(t, manifest, r); row.Outcome != OutcomeFail {
			t.Fatalf("%s (%s)", row.Outcome, row.Reason)
		}
	})
	t.Run("a run that exited non-zero with no waived failure is fail", func(t *testing.T) {
		r := amoResult()
		r.Runs[0].ExitCode = 1
		if row := agg(t, manifest, r); row.Outcome != OutcomeFail {
			t.Fatalf("%s (%s)", row.Outcome, row.Reason)
		}
	})
	t.Run("an SDK version without a cited list is skipped", func(t *testing.T) {
		r := amoResult()
		r.SDKVersion = "v0.13.0"
		if row := agg(t, manifest, r); row.Outcome != OutcomeSkipped {
			t.Fatalf("%s (%s)", row.Outcome, row.Reason)
		}
	})
	t.Run("summary states the label and the alternative", func(t *testing.T) {
		dir := t.TempDir()
		writeResult(t, dir, "result-aa", amoResult())
		m, _ := ParseManifest(strings.NewReader(manifest))
		mx, _, _ := AggregateRunWaivers(m, []byte(manifest), nil, dir, wRunURL, wRepo, wNow)
		s := mx.Summary()
		if !strings.Contains(s, "delivery: at-most-once") || !strings.Contains(s, AtMostOnceLabel) || !strings.Contains(s, "conduit-connector-jetstream") {
			t.Fatalf("summary lacks the label:\n%s", s)
		}
	})
}

// The follow-up from PR 3: for a source-only or destination-only connector the
// SDK skips the other side, so the waiver sibling rule requires only the denied
// tests on the waived test's side.
func TestWaiverSiblingRuleIsPerSide(t *testing.T) {
	denied := SDKSuites["v0.14.1"].Denied
	// final: every source denied test passes, the destination one is skipped by
	// the SDK (source-only connector), or the reverse.
	build := func(skipPrefix string) map[string]string {
		f := map[string]string{}
		for _, d := range denied {
			f["TestAcceptance/"+d.Name] = "pass"
			if strings.HasPrefix(d.Name, skipPrefix) {
				f["TestAcceptance/"+d.Name] = "skip"
			}
		}
		return f
	}
	destTest := "TestAcceptance/TestDestination_Configure_Success"
	for _, tc := range []struct {
		name     string
		test     string
		final    map[string]string
		wantMiss int
	}{
		{"source waiver, source-only connector (destination skipped)", subCfg, build("TestDestination_"), 0},
		{"destination waiver, destination-only connector (source skipped)", destTest, build("TestSource_"), 0},
		{"source waiver, a source denied test did not pass", subCfg, build("TestSource_Read_Success"), 1},
		{"destination waiver, the destination denied test did not pass", destTest, build("TestDestination_"), 1},
		{"specifier waiver still needs every denied test", "TestAcceptance/TestSpecifier_Exists", build("TestDestination_"), 1},
		{"source waiver, both sides present and passing", subCfg, build("none"), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := integrityNotPassed("v0.14.1", tc.test, tc.final)
			if len(got) != tc.wantMiss {
				t.Fatalf("not passed %v, want %d", got, tc.wantMiss)
			}
		})
	}

	t.Run("waiver applies for a source-only connector", func(t *testing.T) {
		tests := []TestResult{{Name: "TestAcceptance", Result: "pass"}, {Name: subCfg, Result: "skip"}}
		for _, d := range denied {
			res := "pass"
			if strings.HasPrefix(d.Name, "TestDestination_") {
				res = "skip"
			}
			tests = append(tests, TestResult{Name: "TestAcceptance/" + d.Name, Result: res})
		}
		ev := EvaluateWaivers(waiverFor(subCfg, nil), wRepo, wSHA, "v0.14.1", tests, wNow)
		if _, ok := ev.Applied[subCfg]; !ok {
			t.Fatalf("waiver not applied: %v", ev.Notes)
		}
		// The destination test the SDK skipped is its own uncovered skip, so the
		// run as a whole is still not pass-waived. Pass-waived for a one-sided
		// connector needs that decided separately; this pins today's behaviour.
		u := partitionNonPass(tests, ev.Applied)
		if len(u.skips) != 1 || !strings.HasSuffix(u.skips[0], "TestDestination_Write_Success") {
			t.Fatalf("uncovered skips %v", u.skips)
		}
	})
	t.Run("waiver still refused when the waived side's tests did not run", func(t *testing.T) {
		tests := []TestResult{{Name: "TestAcceptance", Result: "pass"}, {Name: subCfg, Result: "skip"}}
		ev := EvaluateWaivers(waiverFor(subCfg, nil), wRepo, wSHA, "v0.14.1", tests, wNow)
		if _, ok := ev.Applied[subCfg]; ok {
			t.Fatal("waiver applied without a suite instance")
		}
	})
}

func writeResult(t *testing.T, dir, name string, r Result) {
	t.Helper()
	d := filepath.Join(dir, name)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	b, _ := jsonMarshal(r)
	if err := os.WriteFile(filepath.Join(d, "result.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}
