package labsaccept

import (
	"fmt"
	"strings"
	"testing"
)

func absentOut(test string, line int, msg string) Event {
	return Event{Action: "output", Package: "p", Test: test, Output: fmt.Sprintf("    acceptance_testing.go:%d: %s\n", line, msg)}
}

// sourceOnlyStream is a source-only connector at the given SDK: every source
// test passes except subCfg (skipped, for the waiver), and every destination
// test skips with the SDK's message. mut may alter the destination skip.
func sourceOnlyStream(sdk string, mut func(test string) []Event) []Event {
	suite := SDKSuites[sdk]
	evs := []Event{ev("run", "TestAcceptance")}
	for _, n := range suite.sideTests("TestSource_") {
		full := "TestAcceptance/" + n
		res := "pass"
		if full == subCfg {
			res = "skip"
		}
		evs = append(evs, ev("run", full), ev(res, full))
	}
	names, want := suite.absent(SidesSource)
	for _, n := range names {
		full := "TestAcceptance/" + n
		if mut != nil {
			evs = append(evs, mut(full)...)
			continue
		}
		evs = append(evs, ev("run", full), absentOut(full, want.Line, want.Message), ev("skip", full))
	}
	return append(evs, ev("pass", "TestAcceptance"))
}

func sideCtx(sdk, sides string, ws Waivers) WaiverContext {
	return WaiverContext{Connector: wRepo, SHA: wSHA, SDKVersion: sdk, Waivers: ws, Now: wNow, Sides: sides}
}

func TestSideAbsentSkips(t *testing.T) {
	for _, sdk := range []string{"v0.12.0", "v0.14.1"} {
		line := SDKSuites[sdk].AbsentDestination.Line
		t.Run(sdk+" a source-only connector pass-waives", func(t *testing.T) {
			got := ClassifyWithWaivers(sourceOnlyStream(sdk, nil), Exit{}, acceptRe, sideCtx(sdk, SidesSource, waiverFor(subCfg, nil)))
			if got.Outcome != OutcomePassWaived || len(got.Waived) != 1 || len(got.SideAbsent) != 4 || len(got.Skips) != 1 {
				t.Fatalf("%s (%s) waived %v absent %v skips %v", got.Outcome, got.Reason, got.Waived, got.SideAbsent, got.Skips)
			}
		})
		t.Run(sdk+" a source-only connector with nothing else skipped is a plain pass", func(t *testing.T) {
			evs := sourceOnlyStream(sdk, nil)
			for i := range evs {
				if evs[i].Test == subCfg && evs[i].Action == "skip" {
					evs[i].Action = "pass"
				}
			}
			got := ClassifyWithWaivers(evs, Exit{}, acceptRe, sideCtx(sdk, SidesSource, nil))
			if got.Outcome != OutcomePass || len(got.Skips) != 0 || len(got.SideAbsent) != 4 {
				t.Fatalf("%s (%s) skips %v", got.Outcome, got.Reason, got.Skips)
			}
		})
		t.Run(sdk+" the same run without the manifest declaration stays skipped", func(t *testing.T) {
			got := ClassifyWithWaivers(sourceOnlyStream(sdk, nil), Exit{}, acceptRe, sideCtx(sdk, "", waiverFor(subCfg, nil)))
			if got.Outcome != OutcomeSkipped || len(got.SideAbsent) != 0 {
				t.Fatalf("%s (%s)", got.Outcome, got.Reason)
			}
		})
		t.Run(sdk+" declared the other side: the skips are not absent", func(t *testing.T) {
			got := ClassifyWithWaivers(sourceOnlyStream(sdk, nil), Exit{}, acceptRe, sideCtx(sdk, SidesDestination, waiverFor(subCfg, nil)))
			if got.Outcome == OutcomePass || got.Outcome == OutcomePassWaived || len(got.SideAbsent) != 0 {
				t.Fatalf("%s (%s)", got.Outcome, got.Reason)
			}
		})
		for name, mut := range map[string]func(string) []Event{
			"wrong message": func(full string) []Event {
				return []Event{ev("run", full), absentOut(full, line, "skipped because I felt like it"), ev("skip", full)}
			},
			"right message at the wrong line": func(full string) []Event {
				return []Event{ev("run", full), absentOut(full, line+1, SDKSuites[sdk].AbsentDestination.Message), ev("skip", full)}
			},
			"the source's message on a destination test": func(full string) []Event {
				return []Event{ev("run", full), absentOut(full, line, SDKSuites[sdk].AbsentSource.Message), ev("skip", full)}
			},
			"no output at all": func(full string) []Event { return []Event{ev("run", full), ev("skip", full)} },
			"message with trailing text": func(full string) []Event {
				return []Event{ev("run", full), absentOut(full, line, SDKSuites[sdk].AbsentDestination.Message+" (flaky)"), ev("skip", full)}
			},
		} {
			t.Run(sdk+" "+name+" is an uncovered skip", func(t *testing.T) {
				got := ClassifyWithWaivers(sourceOnlyStream(sdk, mut), Exit{}, acceptRe, sideCtx(sdk, SidesSource, waiverFor(subCfg, nil)))
				if got.Outcome != OutcomeSkipped || len(got.SideAbsent) != 0 || !strings.Contains(strings.Join(got.WaiverNotes, "|"), "side-absent skips refused") {
					t.Fatalf("%s (%s) absent %v notes %v", got.Outcome, got.Reason, got.SideAbsent, got.WaiverNotes)
				}
			})
		}
		t.Run(sdk+" a partial skip: one destination test ran", func(t *testing.T) {
			first := true
			got := ClassifyWithWaivers(sourceOnlyStream(sdk, func(full string) []Event {
				if first {
					first = false
					return []Event{ev("run", full), ev("pass", full)}
				}
				return []Event{ev("run", full), absentOut(full, line, SDKSuites[sdk].AbsentDestination.Message), ev("skip", full)}
			}), Exit{}, acceptRe, sideCtx(sdk, SidesSource, waiverFor(subCfg, nil)))
			if got.Outcome != OutcomeSkipped || len(got.SideAbsent) != 0 {
				t.Fatalf("%s (%s) absent %v", got.Outcome, got.Reason, got.SideAbsent)
			}
		})
		t.Run(sdk+" a partial skip: one destination test missing from the run", func(t *testing.T) {
			first := true
			got := ClassifyWithWaivers(sourceOnlyStream(sdk, func(full string) []Event {
				if first {
					first = false
					return nil
				}
				return []Event{ev("run", full), absentOut(full, line, SDKSuites[sdk].AbsentDestination.Message), ev("skip", full)}
			}), Exit{}, acceptRe, sideCtx(sdk, SidesSource, waiverFor(subCfg, nil)))
			if got.Outcome != OutcomeSkipped || len(got.SideAbsent) != 0 {
				t.Fatalf("%s (%s)", got.Outcome, got.Reason)
			}
		})
	}
	t.Run("an SDK version with no cited list refuses", func(t *testing.T) {
		got := ClassifyWithWaivers(sourceOnlyStream("v0.14.1", nil), Exit{}, acceptRe, sideCtx("v0.13.0", SidesSource, nil))
		if got.Outcome == OutcomePass || len(got.SideAbsent) != 0 {
			t.Fatalf("%s", got.Outcome)
		}
	})
}

func TestSideAbsentCitesAreCited(t *testing.T) {
	for v, s := range SDKSuites {
		if s.AbsentSource.Line == 0 || s.AbsentDestination.Line == 0 || !strings.Contains(s.AbsentSource.Cite, "acceptance_testing.go:") || !strings.Contains(s.AbsentDestination.Cite, "acceptance_testing.go:") {
			t.Errorf("%s: absent-side skips are not cited", v)
		}
		if len(s.sideTests("TestSource_")) != 7 || len(s.sideTests("TestDestination_")) != 4 {
			t.Errorf("%s: side test counts %d/%d", v, len(s.sideTests("TestSource_")), len(s.sideTests("TestDestination_")))
		}
	}
}

func TestManifestSidesAndDestinationVerification(t *testing.T) {
	ok := goodEntry + "  sides: source\n"
	if m, err := ParseManifest(strings.NewReader(ok)); err != nil || m[0].Sides != SidesSource {
		t.Fatalf("%v", err)
	}
	ok = goodEntry + "  destination_verification: none\n  destination_verification_reason: driver returns its input\n"
	if _, err := ParseManifest(strings.NewReader(ok)); err != nil {
		t.Fatal(err)
	}
	for name, doc := range map[string]string{
		"bad sides":                           goodEntry + "  sides: both\n",
		"verification without reason":         goodEntry + "  destination_verification: none\n",
		"reason without verification":         goodEntry + "  destination_verification_reason: x\n",
		"unknown verification":                goodEntry + "  destination_verification: weak\n  destination_verification_reason: x\n",
		"unverified destination, source-only": goodEntry + "  sides: source\n  destination_verification: none\n  destination_verification_reason: x\n",
	} {
		if _, err := ParseManifest(strings.NewReader(doc)); err == nil {
			t.Errorf("%s: expected a lint error", name)
		}
	}
}

const unverifiedWhy = "driver ReadFromDestination returns its input"

func TestDestinationUnverified(t *testing.T) {
	t.Run("at-most-once says so in the result reason", func(t *testing.T) {
		wc := amoCtx("v0.12.0", nil)
		wc.DestinationUnverified = unverifiedWhy
		got := ClassifyWithWaivers(amoStream(inherentThree...), Exit{}, acceptRe, wc)
		if got.Outcome != OutcomeAtMostOnce || !strings.Contains(got.Reason, "destination not verified") || !strings.Contains(got.Reason, "not evidence") {
			t.Fatalf("%s (%s)", got.Outcome, got.Reason)
		}
	})
	t.Run("a plain pass cannot count the unverified destination test", func(t *testing.T) {
		evs := []Event{ev("run", "TestAcceptance")}
		for _, d := range SDKSuites["v0.14.1"].Denied {
			evs = append(evs, ev("run", "TestAcceptance/"+d.Name), ev("pass", "TestAcceptance/"+d.Name))
		}
		evs = append(evs, ev("pass", "TestAcceptance"))
		wc := WaiverContext{SDKVersion: "v0.14.1", Now: wNow}
		if got := ClassifyWithWaivers(evs, Exit{}, acceptRe, wc); got.Outcome != OutcomePass {
			t.Fatalf("control: %s", got.Outcome)
		}
		wc.DestinationUnverified = unverifiedWhy
		if got := ClassifyWithWaivers(evs, Exit{}, acceptRe, wc); got.Outcome != OutcomeSkipped || !strings.Contains(got.Reason, "destination not verified") {
			t.Fatalf("%s (%s)", got.Outcome, got.Reason)
		}
	})
	t.Run("the label names destination loss", func(t *testing.T) {
		e := Entry{Delivery: DeliveryAtMostOnce, DeliveryAlternative: "https://github.com/ConduitIO/conduit-connector-jetstream",
			DestinationVerification: DestinationUnverifiedNone, DestinationVerificationReason: unverifiedWhy}
		n := DeliveryNote(e)
		for _, w := range []string{AtMostOnceLabel, AtMostOnceDestinationLabel, "slow subscriber", "leafnode", "server restarts before delivery", "can duplicate", "slow consumer", "not yet read", "conduit-connector-jetstream", "Destination not verified: " + unverifiedWhy} {
			if !strings.Contains(n, w) {
				t.Errorf("note lacks %q: %s", w, n)
			}
		}
	})
	t.Run("the label follows the sides the connector has", func(t *testing.T) {
		base := Entry{Delivery: DeliveryAtMostOnce, DeliveryAlternative: "https://github.com/ConduitIO/conduit-connector-jetstream"}
		for _, tc := range []struct {
			sides            string
			wantSrc, wantDst bool
		}{{"", true, true}, {SidesSource, true, false}, {SidesDestination, false, true}} {
			e := base
			e.Sides = tc.sides
			n := DeliveryNote(e)
			if strings.Contains(n, AtMostOnceLabel) != tc.wantSrc || strings.Contains(n, AtMostOnceDestinationLabel) != tc.wantDst {
				t.Errorf("sides %q: %s", tc.sides, n)
			}
		}
	})
	t.Run("aggregate records the destination as unverified and downgrades a pass", func(t *testing.T) {
		manifest := "- {repo: " + wRepo + ", commit: " + wSHA + ", suite: v1, system: real, services: none, destination_verification: none, destination_verification_reason: " + unverifiedWhy + "}\n"
		dir := t.TempDir()
		r := goodPass()
		r.Repo, r.Commit, r.RunURL = wRepo, wSHA, wRunURL
		writeResult(t, dir, "result-aa", r)
		m, err := ParseManifest(strings.NewReader(manifest))
		if err != nil {
			t.Fatal(err)
		}
		mx, _, _ := AggregateRunWaivers(m, []byte(manifest), nil, dir, wRunURL, wRepo, wNow)
		row := mx.Entries[0]
		if row.Outcome != OutcomeSkipped || row.DestinationVerification != DestinationUnverifiedNone || !strings.Contains(row.Reason, "not evidence") {
			t.Fatalf("%s (%s) %q", row.Outcome, row.Reason, row.DestinationVerification)
		}
	})
	t.Run("aggregate at-most-once keeps the category and adds the note", func(t *testing.T) {
		manifest := strings.ReplaceAll(amoManifest, strings.Repeat("a", 40), wSHA)
		manifest = strings.Replace(manifest, "}\n", ", destination_verification: none, destination_verification_reason: "+unverifiedWhy+"}\n", 1)
		dir := t.TempDir()
		writeResult(t, dir, "result-aa", amoResult())
		m, err := ParseManifest(strings.NewReader(manifest))
		if err != nil {
			t.Fatal(err)
		}
		mx, _, _ := AggregateRunWaivers(m, []byte(manifest), nil, dir, wRunURL, wRepo, wNow)
		row := mx.Entries[0]
		if row.Outcome != OutcomeAtMostOnce || !strings.Contains(row.Reason, "destination not verified") || !strings.Contains(row.DeliveryNote, "Destination not verified") {
			t.Fatalf("%s (%s) %s", row.Outcome, row.Reason, row.DeliveryNote)
		}
		if !strings.Contains(mx.Summary(), AtMostOnceDestinationLabel) {
			t.Fatal("summary lacks the destination label")
		}
	})
}

func TestAggregateSideAbsent(t *testing.T) {
	manifest := "- {repo: " + wRepo + ", commit: " + wSHA + ", suite: v1, system: real, services: none, sides: source}\n"
	build := func() Result {
		r := waivedResult()
		r.SDKVersion = "v0.14.1"
		r.Tests = []TestResult{{Name: "TestAcceptance", Result: "pass"}}
		r.Skips, r.SideAbsent = []string{}, []string{}
		for _, n := range SDKSuites["v0.14.1"].sideTests("TestSource_") {
			res := "pass"
			if "TestAcceptance/"+n == subCfg {
				res = "skip"
				r.Skips = append(r.Skips, subCfg)
			}
			r.Tests = append(r.Tests, TestResult{Name: "TestAcceptance/" + n, Result: res})
		}
		for _, n := range SDKSuites["v0.14.1"].sideTests("TestDestination_") {
			r.Tests = append(r.Tests, TestResult{Name: "TestAcceptance/" + n, Result: "skip"})
			r.SideAbsent = append(r.SideAbsent, "TestAcceptance/"+n)
		}
		return r
	}
	agg := func(t *testing.T, manifest string, r Result) MatrixEntry {
		t.Helper()
		dir := t.TempDir()
		writeResult(t, dir, "result-aa", r)
		m, err := ParseManifest(strings.NewReader(manifest))
		if err != nil {
			t.Fatal(err)
		}
		mx, _, err := AggregateRunWaivers(m, []byte(manifest), waiverFor(subCfg, nil), dir, wRunURL, wRepo, wNow)
		if err != nil {
			t.Fatal(err)
		}
		return mx.Entries[0]
	}
	if err := build().Validate(true); err != nil {
		t.Fatalf("good one-sided result rejected: %v", err)
	}
	if row := agg(t, manifest, build()); row.Outcome != OutcomePassWaived || len(row.Waived) != 1 {
		t.Fatalf("%s (%s)", row.Outcome, row.Reason)
	}
	t.Run("a result cannot claim side-absent for a two-sided entry", func(t *testing.T) {
		plain := strings.Replace(manifest, ", sides: source", "", 1)
		if row := agg(t, plain, build()); row.Outcome == OutcomePassWaived || row.Outcome == OutcomePass {
			t.Fatalf("%s", row.Outcome)
		}
	})
	t.Run("a partial side-absent list is refused", func(t *testing.T) {
		r := build()
		r.SideAbsent = r.SideAbsent[:2]
		if row := agg(t, manifest, r); row.Outcome == OutcomePassWaived {
			t.Fatalf("%s", row.Outcome)
		}
	})
	t.Run("a side-absent claim for a test that did not skip is rejected", func(t *testing.T) {
		r := build()
		r.SideAbsent = append(r.SideAbsent, "TestAcceptance/TestSource_Read_Timeout")
		if err := r.Validate(true); err == nil {
			t.Fatal("accepted")
		}
	})
}
