package labsaccept

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
)

// ResultSchemaVersion is bumped on any incompatible change to Result.
const ResultSchemaVersion = 1

// Size caps for untrusted result files.
const (
	MaxResultBytes = 1 << 20
	MaxTests       = 2000
	MaxString      = 500
)

// RunURLPattern is the only run URL a result may carry: a run of this repository.
var RunURLPattern = regexp.MustCompile(`^https://github\.com/ConduitIO/labs-acceptance/actions/runs/[0-9]{1,20}$`)

var (
	sha256Re  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	versionRe = regexp.MustCompile(`^(none|v[0-9]+\.[0-9]+\.[0-9]+[0-9A-Za-z.+-]{0,60}|\(devel\))$`)
)

// RunRecord summarises one execution of the test binary.
type RunRecord struct {
	Outcome    Outcome `json:"outcome"`
	ExitCode   int     `json:"exit_code"`
	DurationMS int64   `json:"duration_ms"`
	Total      int     `json:"tests_total"`
	Passed     int     `json:"tests_pass"`
	Skipped    int     `json:"tests_skip"`
	Failed     int     `json:"tests_fail"`
}

// ImageDigest identifies a container image a compose run used. Locally built
// images have no repo digest; the image ID is recorded either way.
type ImageDigest struct {
	Image      string `json:"image"`
	ID         string `json:"id"`
	RepoDigest string `json:"repo_digest,omitempty"`
}

// AcceptanceSuite names the suite that produced the evidence. For v1 the suite
// ships inside the connector SDK and has no revision of its own, so Revision is
// "sdk@<version from the pinned go.mod>".
type AcceptanceSuite struct {
	Level    string `json:"level"`
	Revision string `json:"revision"`
}

// Result is the per-connector evidence record, `result.json`. It is produced by
// the runner on an ephemeral job that runs third-party code, so consumers treat
// it as untrusted input and call Validate before using any field.
type Result struct {
	SchemaVersion   int             `json:"schema_version"`
	Repo            string          `json:"repo"`
	Commit          string          `json:"commit"`
	Suite           string          `json:"suite"`
	System          string          `json:"system"`
	Outcome         Outcome         `json:"outcome"`
	Reason          string          `json:"reason"`
	SDKVersion      string          `json:"sdk_version"`
	CommonsVersion  string          `json:"commons_version"`
	GoDirective     string          `json:"go_directive"`
	GoToolchain     string          `json:"go_toolchain"`
	AcceptanceSuite AcceptanceSuite `json:"acceptance_suite"`
	Runs            []RunRecord     `json:"runs"`
	Tests           []TestResult    `json:"tests"`
	Skips           []string        `json:"skips"`
	// SideAbsent lists skips of the side a manifest-declared one-sided connector
	// lacks, each printed with the SDK's exact skip message. Not in Skips.
	SideAbsent     []string        `json:"side_absent"`
	Waived         []AppliedWaiver `json:"waived"`
	FakeIndicators []string        `json:"fake_indicators"`
	BinarySHA256   string          `json:"binary_sha256"`
	ImageDigests   []ImageDigest   `json:"image_digests"`
	RunURL         string          `json:"run_url"`
	RanAt          string          `json:"ran_at"`
	RunnerVersion  string          `json:"runner_version"`
}

// Sanitize makes s safe to print into Markdown or a log: printable ASCII only,
// no pipes or backticks, capped in length. Test names and reasons derive from
// untrusted output.
func Sanitize(s string) string { return sanitizeN(s, MaxString) }

// MaxNote caps a delivery note: both side labels, the alternative and a
// destination-verification reason of up to MaxString bytes.
const MaxNote = 2000

// sanitizeN is Sanitize with a caller-chosen cap.
func sanitizeN(s string, limit int) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '|' || r == '`' || r == '<' || r == '>' || r == '\\':
			b.WriteByte('_')
		case r >= 0x20 && r < 0x7f:
			b.WriteRune(r)
		default:
			b.WriteByte('?')
		}
		if b.Len() >= limit {
			break
		}
	}
	return b.String()
}

// DecodeResult strictly decodes a result file: size-capped, unknown fields and
// trailing data rejected. It does not validate field contents; call Validate.
func DecodeResult(r io.Reader) (Result, error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxResultBytes+1))
	if err != nil {
		return Result{}, err
	}
	if len(data) > MaxResultBytes {
		return Result{}, fmt.Errorf("result exceeds %d bytes", MaxResultBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var res Result
	if err := dec.Decode(&res); err != nil {
		return Result{}, fmt.Errorf("result is not valid: %w", err)
	}
	if dec.More() {
		return Result{}, errors.New("result has trailing data")
	}
	return res, nil
}

// Validate checks every field against the schema. requireCIURL demands a
// run_url that is a run of this repository (aggregation sets it; a local run
// leaves run_url empty and is not accepted as evidence).
func (r Result) Validate(requireCIURL bool) error {
	var p []string
	add := func(f string, a ...any) { p = append(p, fmt.Sprintf(f, a...)) }
	if r.SchemaVersion != ResultSchemaVersion {
		add("schema_version %d is not %d", r.SchemaVersion, ResultSchemaVersion)
	}
	if !repoRe.MatchString(r.Repo) {
		add("repo has an invalid shape")
	}
	if !commitRe.MatchString(r.Commit) {
		add("commit is not a 40-hex SHA")
	}
	if r.Suite != SuiteV1 && r.Suite != SuiteV2 {
		add("suite is not v1 or v2")
	}
	if r.System != SystemReal && r.System != SystemFake {
		add("system is not real or fake")
	}
	if !r.Outcome.Valid() {
		add("outcome is not in the closed set")
	}
	if r.Outcome == OutcomeIntegrity {
		add("outcome data-integrity-open is assigned by the gate, never by a run")
	}
	for name, v := range map[string]string{"sdk_version": r.SDKVersion, "commons_version": r.CommonsVersion} {
		if !versionRe.MatchString(v) {
			add("%s has an invalid shape", name)
		}
	}
	for name, v := range map[string]string{"reason": r.Reason, "go_directive": r.GoDirective, "go_toolchain": r.GoToolchain,
		"runner_version": r.RunnerVersion, "acceptance_suite.revision": r.AcceptanceSuite.Revision} {
		if len(v) > MaxString {
			add("%s is longer than %d bytes", name, MaxString)
		}
	}
	if r.AcceptanceSuite.Level != r.Suite {
		add("acceptance_suite.level does not match suite")
	}
	if r.BinarySHA256 != "" && !sha256Re.MatchString(r.BinarySHA256) {
		add("binary_sha256 is not a sha256")
	}
	if r.Outcome.passLike() && r.BinarySHA256 == "" {
		add("a pass must carry the test binary hash")
	}
	if len(r.Tests) > MaxTests {
		add("more than %d tests", MaxTests)
	}
	for _, t := range r.Tests {
		if len(t.Name) > MaxString || (t.Result != "pass" && t.Result != "fail" && t.Result != "skip" && t.Result != "incomplete") {
			add("test entry is malformed")
			break
		}
	}
	if r.Outcome == OutcomePass {
		if len(r.Runs) < 2 {
			add("a pass needs two agreeing runs, got %d", len(r.Runs))
		}
		for _, run := range r.Runs {
			if run.Outcome != OutcomePass {
				add("a pass cannot contain a non-pass run")
			}
		}
		if len(r.Skips) > 0 || r.System != SystemReal || len(r.FakeIndicators) > 0 {
			add("a pass cannot carry skips, a non-real system or fake indicators")
		}
	}
	if r.Outcome == OutcomePassWaived {
		if len(r.Runs) < 2 {
			add("a pass-waived needs two agreeing runs, got %d", len(r.Runs))
		}
		for _, run := range r.Runs {
			if run.Outcome != OutcomePassWaived {
				add("a pass-waived cannot contain a run that is not pass-waived")
				break
			}
		}
		if r.System != SystemReal || len(r.FakeIndicators) > 0 {
			add("a pass-waived cannot carry a non-real system or fake indicators")
		}
		if len(r.Waived) == 0 {
			add("a pass-waived must list the waivers that cover its skips and failures")
		}
	} else if r.Outcome != OutcomeAtMostOnce && len(r.Waived) > 0 {
		add("only a pass-waived or at-most-once may list waived tests")
	}
	if r.Outcome == OutcomeAtMostOnce {
		if len(r.Runs) < 2 {
			add("an at-most-once needs two agreeing runs, got %d", len(r.Runs))
		}
		for _, run := range r.Runs {
			if run.Outcome != OutcomeAtMostOnce {
				add("an at-most-once cannot contain a run that is not at-most-once")
				break
			}
		}
		if r.System != SystemReal || len(r.FakeIndicators) > 0 {
			add("an at-most-once cannot carry a non-real system or fake indicators")
		}
	}
	if len(r.Waived) > MaxTests {
		add("more than %d waived tests", MaxTests)
	}
	final := map[string]string{}
	for _, t := range r.Tests {
		final[t.Name] = t.Result
	}
	for _, w := range r.Waived {
		if len(w.Test) > MaxString || len(w.Reason) > MaxString || !waiverIssueRe.MatchString(w.Issue) {
			add("waived entry is malformed")
			break
		}
		if _, err := time.Parse(waiverDateLayout, w.Expires); err != nil {
			add("waived entry has a malformed expiry")
			break
		}
		if res := final[w.Test]; (res != "skip" && res != "fail") || res != w.Result {
			add("waived test %s does not appear in tests as a %s", Sanitize(w.Test), Sanitize(w.Result))
			break
		}
		if ok, _ := CheckWaivable(r.SDKVersion, w.Test); !ok {
			add("waived test %s is not waivable for SDK %s", Sanitize(w.Test), Sanitize(r.SDKVersion))
			break
		}
	}
	if len(r.SideAbsent) > MaxTests {
		add("more than %d side-absent tests", MaxTests)
	}
	for _, n := range r.SideAbsent {
		if len(n) > MaxString || final[n] != "skip" {
			add("side-absent test %s does not appear in tests as a skip", Sanitize(n))
			break
		}
	}
	if len(r.Runs) > 8 || len(r.Skips) > MaxTests || len(r.FakeIndicators) > 50 || len(r.ImageDigests) > 50 {
		add("a list exceeds its cap")
	}
	for _, run := range r.Runs {
		if !run.Outcome.Valid() {
			add("run outcome is not in the closed set")
			break
		}
	}
	for _, im := range r.ImageDigests {
		if len(im.Image) > MaxString || len(im.ID) > MaxString || len(im.RepoDigest) > MaxString {
			add("image digest entry is too long")
			break
		}
	}
	if requireCIURL {
		if !RunURLPattern.MatchString(r.RunURL) {
			add("run_url must be a run of ConduitIO/labs-acceptance")
		}
	} else if r.RunURL != "" && !RunURLPattern.MatchString(r.RunURL) {
		add("run_url has an invalid shape")
	}
	if _, err := time.Parse(time.RFC3339, r.RanAt); err != nil {
		add("ran_at is not RFC 3339")
	}
	if len(p) > 0 {
		return errors.New("invalid result: " + strings.Join(p, "; "))
	}
	return nil
}

func jsonMarshal(r Result) ([]byte, error) { return json.MarshalIndent(r, "", "  ") }
