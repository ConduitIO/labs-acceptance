package labsaccept

import (
	"encoding/json"
	"strings"
	"testing"
)

func goodPass() Result {
	return Result{
		SchemaVersion: 1, Repo: "conduitio-labs/conduit-connector-x", Commit: strings.Repeat("a", 40), Suite: SuiteV1, System: SystemReal,
		Outcome: OutcomePass, Reason: "ok", SDKVersion: "v0.14.1", CommonsVersion: "v0.6.0", GoDirective: "1.24.2", GoToolchain: "go1.25.5",
		AcceptanceSuite: AcceptanceSuite{Level: SuiteV1, Revision: "sdk@v0.14.1"},
		Runs:            []RunRecord{{Outcome: OutcomePass}, {Outcome: OutcomePass}},
		Tests:           []TestResult{{Name: "TestAcceptance", Result: "pass"}}, Skips: []string{}, FakeIndicators: []string{}, ImageDigests: []ImageDigest{},
		BinarySHA256: strings.Repeat("b", 64), RunURL: "https://github.com/ConduitIO/labs-acceptance/actions/runs/123", RanAt: "2026-12-04T00:00:00Z", RunnerVersion: "dev",
	}
}

func TestValidate(t *testing.T) {
	if err := goodPass().Validate(true); err != nil {
		t.Fatalf("good result rejected: %v", err)
	}
	mut := map[string]func(*Result){
		"run url from another repo":   func(r *Result) { r.RunURL = "https://github.com/ConduitIO/conduit/actions/runs/1" },
		"run url with query":          func(r *Result) { r.RunURL += "?x=1" },
		"empty run url":               func(r *Result) { r.RunURL = "" },
		"pass with one run":           func(r *Result) { r.Runs = r.Runs[:1] },
		"pass with a failing run":     func(r *Result) { r.Runs[1].Outcome = OutcomeFail },
		"pass with skips":             func(r *Result) { r.Skips = []string{"x"} },
		"pass on a fake system":       func(r *Result) { r.System = SystemFake },
		"pass with fake indicators":   func(r *Result) { r.FakeIndicators = []string{"x"} },
		"pass without binary hash":    func(r *Result) { r.BinarySHA256 = "" },
		"outcome outside the set":     func(r *Result) { r.Outcome = "great" },
		"run claims data-integrity":   func(r *Result) { r.Outcome = OutcomeIntegrity },
		"bad commit":                  func(r *Result) { r.Commit = "main" },
		"suite level mismatch":        func(r *Result) { r.AcceptanceSuite.Level = SuiteV2 },
		"too many tests":              func(r *Result) { r.Tests = make([]TestResult, MaxTests+1) },
		"oversized reason":            func(r *Result) { r.Reason = strings.Repeat("a", MaxString+1) },
		"bad sdk version":             func(r *Result) { r.SDKVersion = "latest; rm -rf /" },
		"bad time":                    func(r *Result) { r.RanAt = "yesterday" },
		"test result outside the set": func(r *Result) { r.Tests[0].Result = "passed" },
	}
	for name, f := range mut {
		t.Run(name, func(t *testing.T) {
			r := goodPass()
			f(&r)
			if err := r.Validate(true); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

func TestDecodeResultStrict(t *testing.T) {
	b, _ := json.Marshal(goodPass())
	if _, err := DecodeResult(strings.NewReader(string(b))); err != nil {
		t.Fatal(err)
	}
	extra := strings.Replace(string(b), `{"schema_version"`, `{"unexpected":1,"schema_version"`, 1)
	for name, in := range map[string]string{
		"unknown field": extra,
		"trailing data": string(b) + `{}`,
		"oversize":      `{"reason":"` + strings.Repeat("a", MaxResultBytes) + `"}`,
		"not json":      "PASS",
	} {
		if _, err := DecodeResult(strings.NewReader(in)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestSanitize(t *testing.T) {
	got := Sanitize("a|b`c\nd<script>\x00é" + strings.Repeat("z", 1000))
	if strings.ContainsAny(got, "|`\n<>\x00é") || len(got) > MaxString+4 {
		t.Fatalf("not sanitized: %q", got)
	}
}
