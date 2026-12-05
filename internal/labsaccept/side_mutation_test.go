package labsaccept

import (
	"strings"
	"testing"
)

// These tests pin each sides check on its own. absent used to map "" to the
// source side, which masked every caller's guard: removing a guard changed no
// result. absent now panics on an undeclared or unknown value, and the tests
// below assert what each guard returns for it.

func TestAbsentRejectsUndeclaredSides(t *testing.T) {
	suite := SDKSuites["v0.14.1"]
	for _, sides := range []string{"", "both", "Source", "source "} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("absent(%q) did not panic", sides)
				}
			}()
			suite.absent(sides)
		}()
	}
	if n, _ := suite.absent(SidesSource); len(n) == 0 || !strings.HasPrefix(n[0], "TestDestination_") {
		t.Fatalf("source-only lacks the destination tests, got %v", n)
	}
	if n, _ := suite.absent(SidesDestination); len(n) == 0 || !strings.HasPrefix(n[0], "TestSource_") {
		t.Fatalf("destination-only lacks the source tests, got %v", n)
	}
}

func TestSideAbsentUndeclaredClaimsNothing(t *testing.T) {
	for _, sides := range []string{"", "both"} {
		got, notes := sideAbsent(sides, "v0.14.1", []string{"TestAcceptance"}, map[string]string{}, map[string]string{})
		if len(got) != 0 || len(notes) != 0 {
			t.Errorf("sides %q: absent %v notes %v, want neither", sides, got, notes)
		}
	}
	// Declared, but the SDK version has no cited list: refused with a note.
	if got, notes := sideAbsent(SidesSource, "v0.0.1", []string{"TestAcceptance"}, nil, nil); len(got) != 0 || len(notes) != 1 {
		t.Errorf("unknown sdk: absent %v notes %v", got, notes)
	}
}

// plainSidesResult is a plain pass of a source-only connector that claims the
// destination tests as side-absent skips.
func plainSidesResult() Result {
	r := goodPass()
	r.Repo, r.Commit, r.RunURL = wRepo, wSHA, wRunURL
	r.Skips, r.SideAbsent = []string{}, []string{}
	r.Tests = []TestResult{{Name: "TestAcceptance", Result: "pass"}}
	for _, n := range SDKSuites["v0.14.1"].sideTests("TestSource_") {
		r.Tests = append(r.Tests, TestResult{Name: "TestAcceptance/" + n, Result: "pass"})
	}
	for _, n := range SDKSuites["v0.14.1"].sideTests("TestDestination_") {
		r.Tests = append(r.Tests, TestResult{Name: "TestAcceptance/" + n, Result: "skip"})
		r.SideAbsent = append(r.SideAbsent, "TestAcceptance/"+n)
	}
	return r
}

func TestVerifyPlainPassSides(t *testing.T) {
	src := Entry{Sides: SidesSource}
	if oc, why := verifyPlainPassSides(plainSidesResult(), src); oc != OutcomePass {
		t.Fatalf("control: %s (%s)", oc, why)
	}
	refused := map[string]struct {
		mut func(*Result)
		e   Entry
	}{
		"no sides declared":                 {func(*Result) {}, Entry{}},
		"unknown sides declared":            {func(*Result) {}, Entry{Sides: "both"}},
		"the other side declared":           {func(*Result) {}, Entry{Sides: SidesDestination}},
		"run pattern does not compile":      {func(*Result) {}, Entry{Sides: SidesSource, Run: "("}},
		"unknown sdk version":               {func(r *Result) { r.SDKVersion = "v0.0.1" }, src},
		"a claimed test did not skip":       {func(r *Result) { r.Tests[len(r.Tests)-1].Result = "pass" }, src},
		"partial claim":                     {func(r *Result) { r.SideAbsent = r.SideAbsent[:1] }, src},
		"claim names a test of the present": {func(r *Result) { r.SideAbsent[0] = "TestAcceptance/TestSource_Read_Timeout" }, src},
	}
	for name, tc := range refused {
		t.Run(name, func(t *testing.T) {
			r := plainSidesResult()
			tc.mut(&r)
			if oc, why := verifyPlainPassSides(r, tc.e); oc != OutcomeFail || !strings.HasPrefix(why, "pass claimed but ") {
				t.Fatalf("%s (%s), want fail", oc, why)
			}
		})
	}
}

func TestClaimedSideAbsentReasons(t *testing.T) {
	tops := []string{"TestAcceptance"}
	final := func(r Result) map[string]string {
		m := map[string]string{}
		for _, t := range r.Tests {
			m[t.Name] = t.Result
		}
		return m
	}
	r := plainSidesResult()
	if got, why := claimedSideAbsent(r, Entry{Sides: SidesSource}, tops, final(r)); why != "" || len(got) != len(r.SideAbsent) {
		t.Fatalf("control: %v %q", got, why)
	}
	empty := plainSidesResult()
	empty.SideAbsent = nil
	if got, why := claimedSideAbsent(empty, Entry{}, tops, final(empty)); why != "" || len(got) != 0 {
		t.Fatalf("no claim must pass untouched: %v %q", got, why)
	}
	for _, tc := range []struct{ name, sides, want string }{
		{"undeclared", "", "does not declare the connector one-sided"},
		{"unknown", "both", "does not declare the connector one-sided"},
	} {
		if _, why := claimedSideAbsent(r, Entry{Sides: tc.sides}, tops, final(r)); !strings.Contains(why, tc.want) {
			t.Errorf("%s: %q", tc.name, why)
		}
	}
	bad := plainSidesResult()
	bad.SDKVersion = "v0.0.1"
	if _, why := claimedSideAbsent(bad, Entry{Sides: SidesSource}, tops, final(bad)); !strings.Contains(why, "no cited acceptance-suite list") {
		t.Errorf("sdk: %q", why)
	}
	notSkip := plainSidesResult()
	notSkip.Tests[len(notSkip.Tests)-1].Result = "pass"
	if _, why := claimedSideAbsent(notSkip, Entry{Sides: SidesSource}, tops, final(notSkip)); !strings.Contains(why, "is not a skip") {
		t.Errorf("not a skip: %q", why)
	}
	part := plainSidesResult()
	part.SideAbsent = part.SideAbsent[:1]
	if _, why := claimedSideAbsent(part, Entry{Sides: SidesSource}, tops, final(part)); !strings.Contains(why, "not exactly every test") {
		t.Errorf("partial: %q", why)
	}
	wrong := plainSidesResult()
	wrong.SideAbsent[0] = "TestAcceptance/TestSource_Read_Timeout"
	if _, why := claimedSideAbsent(wrong, Entry{Sides: SidesSource}, tops, final(wrong)); !strings.Contains(why, "not a test of the absent side") {
		t.Errorf("wrong: %q", why)
	}
}
