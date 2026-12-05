package labsaccept

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// MatrixSchemaVersion is bumped on any incompatible change to Matrix.
const MatrixSchemaVersion = 1

// ArtifactPrefix is the directory prefix of each job's result artifact: results/<prefix><name>/result.json.
const ArtifactPrefix = "result-"

// IntegrityGateBlocker is attached to every entry until the integrity gate
// (design section 1a) exists. A pass is not listable without it: a green
// acceptance v1 run says nothing about acks, crashes or ordering.
const IntegrityGateBlocker = "integrity gate (catalog/integrity-gaps.yaml) is not implemented; a pass is evidence of a run, not of safety"

// CrossEntryForgeryBlocker is attached to every row until a consumer can bind
// a run to the one entry it was produced for. Each entry runs in its own workflow
// run, so a runtime token reaches only that run's artifacts; but nothing yet
// checks, on the consuming side, that the run a result came from is the run
// dedicated to that connector (design PR 3: the conduit pull job binds the run id
// to its entry). Until it does, a result from a shared run could forge a
// neighbour's row, so no row is listable.
const CrossEntryForgeryBlocker = "run-to-entry binding is not verified by a consumer yet; results are not proven to come from the run dedicated to this connector"

// MatrixEntry is one connector's row in the aggregate.
type MatrixEntry struct {
	Repo     string   `json:"repo"`
	Commit   string   `json:"commit"`
	Suite    string   `json:"suite"`
	Outcome  Outcome  `json:"outcome"`
	Reason   string   `json:"reason"`
	Listable bool     `json:"listable"`
	Blockers []string `json:"blockers"`
	// Waived lists the reviewed waivers behind a pass-waived outcome, each with its
	// reason and tracking issue. Empty for every other outcome.
	Waived []AppliedWaiver `json:"waived"`
	// Delivery is the manifest's delivery declaration, "" or "at-most-once". It
	// comes from the manifest, never from a result.
	Delivery string `json:"delivery"`
	// Sides and DestinationVerification are the manifest's declarations, never a
	// result's. DestinationVerification "none" means the destination acceptance
	// test cannot observe delivery and is not evidence.
	Sides                   string `json:"sides"`
	DestinationVerification string `json:"destination_verification"`
	// DeliveryNote is the label shown with an at-most-once entry: what is lost
	// and where to get at-least-once delivery. Empty for other entries.
	DeliveryNote string `json:"delivery_note"`
	// WaiverNotes reports this connector's waivers that did not apply (expired,
	// wrong SHA, test did not run or passed, denylisted). Reported, never failing.
	WaiverNotes []string `json:"waiver_notes"`
	// Result is the validated per-connector evidence; nil when the outcome was
	// decided without a run (needs-secrets, pending, no result produced).
	Result *Result `json:"result,omitempty"`
}

// AtMostOnceLabel is what at-most-once means, shown wherever the category is.
const AtMostOnceLabel = "Source: messages published while the pipeline is stopped, restarting or disconnected are lost; messages a slow consumer drops are lost; messages received but not yet read are discarded at stop; records not yet durably written downstream are lost at a crash."

// AtMostOnceDestinationLabel is the destination half of the category: a
// publish-subscribe destination gets no acknowledgement from any receiver. It
// follows the delivery-semantics section of conduit-connector-nats-pubsub
// (#183): the server has every record Conduit acks, and can still lose it.
const AtMostOnceDestinationLabel = "Destination: records are lost when no subscriber is connected, when a slow subscriber is dropped by the server, when a cluster route, gateway or leafnode link fails, and when the server restarts before delivery, after Conduit acked them; any failed Write can duplicate records."

// DeliveryNote is the full label for an entry: the loss statement for each side
// the connector has, and the at-least-once alternative the manifest names. A
// source-only entry does not carry the destination label, nor a destination-only
// entry the source label.
func DeliveryNote(e Entry) string {
	if e.Delivery != DeliveryAtMostOnce {
		return ""
	}
	var parts []string
	if e.Sides != SidesDestination {
		parts = append(parts, AtMostOnceLabel)
	}
	if e.Sides != SidesSource {
		parts = append(parts, AtMostOnceDestinationLabel)
	}
	note := strings.Join(parts, " ") + " For at-least-once delivery use " + e.DeliveryAlternative + "."
	if e.DestinationVerification == DestinationUnverifiedNone {
		note += " Destination not verified: " + e.DestinationVerificationReason
	}
	return note
}

// OutcomeLabel is the outcome as shown to people: pass-waived carries its count,
// "pass-waived (2)", so it can never be read as a plain pass.
func (e MatrixEntry) OutcomeLabel() string {
	if e.Outcome == OutcomePassWaived {
		return fmt.Sprintf("%s (%d)", e.Outcome, len(e.Waived))
	}
	return string(e.Outcome)
}

// Matrix is the aggregate over a manifest and a directory of results.
type Matrix struct {
	SchemaVersion  int             `json:"schema_version"`
	GeneratedAt    string          `json:"generated_at"`
	ManifestSHA256 string          `json:"manifest_sha256"`
	RunURL         string          `json:"run_url"`
	Counts         map[Outcome]int `json:"counts"`
	// Entry is the one manifest repo this run was dedicated to; empty for a
	// multi-entry aggregate (tests only).
	Entry string `json:"entry,omitempty"`
	// Publishable is false in every version of this output that exists today.
	// Nothing may build a listing from it; PublishBlockers says why. A consumer
	// must refuse a matrix whose Publishable is not true, so a listing cannot be
	// produced by accident from this workflow.
	Publishable     bool          `json:"publishable"`
	PublishBlockers []string      `json:"publish_blockers"`
	Entries         []MatrixEntry `json:"entries"`
}

// Aggregate joins the manifest with the results found under resultsDir
// (resultsDir/<anything>/result.json). Every manifest entry gets exactly one row:
//
//   - needs-secrets and pending entries are decided without a run;
//   - a missing, malformed, oversized or mismatched result is infra-failed or fail,
//     never skipped and never pass;
//   - a result for a repo or commit not in the manifest is ignored and reported.
//
// Results are untrusted input: each is decoded strictly and validated, and its
// repo, commit and suite must equal the manifest entry's.
func Aggregate(m Manifest, manifestBytes []byte, resultsDir, runURL string, now time.Time) (Matrix, []string, error) {
	return AggregateRun(m, manifestBytes, resultsDir, runURL, "", now)
}

// AggregateRun is Aggregate for a workflow run dedicated to one entry. When
// entryRepo is set, only that entry is reported, and a result is accepted only if
// its repo is that entry, it sits in that entry's artifact directory, and its
// run_url is this run's. This is a second line of defence: the first is that the
// run's token cannot reach another run's artifacts at all.
func AggregateRun(m Manifest, manifestBytes []byte, resultsDir, runURL, entryRepo string, now time.Time) (Matrix, []string, error) {
	return AggregateRunWaivers(m, manifestBytes, nil, resultsDir, runURL, entryRepo, now)
}

// AggregateRunWaivers is AggregateRun with the reviewed waivers. A result is
// untrusted, so a pass-waived outcome is re-derived here from the result's own
// test list and the waivers on disk: it stands only if every skip and failure is
// covered by a waiver that matches connector, SHA and test exactly, is unexpired
// and is not denylisted. Otherwise the row is skipped or fail, and says why.
func AggregateRunWaivers(m Manifest, manifestBytes []byte, ws Waivers, resultsDir, runURL, entryRepo string, now time.Time) (Matrix, []string, error) {
	if entryRepo != "" {
		e, ok := m.Find(entryRepo)
		if !ok {
			return Matrix{}, nil, fmt.Errorf("%q is not in the manifest", entryRepo)
		}
		m = Manifest{e}
	}
	sum := sha256.Sum256(manifestBytes)
	mx := Matrix{SchemaVersion: MatrixSchemaVersion, GeneratedAt: now.UTC().Format(time.RFC3339),
		ManifestSHA256: hex.EncodeToString(sum[:]), RunURL: runURL, Counts: map[Outcome]int{}, Entries: []MatrixEntry{},
		Entry: entryRepo, Publishable: false, PublishBlockers: []string{IntegrityGateBlocker, CrossEntryForgeryBlocker}}
	var notes []string

	found := map[string]Result{}
	bad := map[string]string{}
	paths, err := filepath.Glob(filepath.Join(resultsDir, "*", "result.json"))
	if err != nil {
		return mx, nil, err
	}
	direct, _ := filepath.Glob(filepath.Join(resultsDir, "result.json"))
	paths = append(paths, direct...)
	sort.Strings(paths)
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			notes = append(notes, fmt.Sprintf("%s: unreadable: %v", p, err))
			continue
		}
		res, derr := DecodeResult(f)
		f.Close()
		if derr == nil {
			derr = res.Validate(true)
		}
		if derr != nil {
			// Attribute the failure to an entry only through the directory name,
			// never through content that failed validation.
			bad[filepath.Base(filepath.Dir(p))] = Sanitize(derr.Error())
			notes = append(notes, fmt.Sprintf("%s: rejected: %s", p, Sanitize(derr.Error())))
			continue
		}
		// A job may only report for its own entry: the artifact directory name is
		// set by the workflow, the content by untrusted code.
		want := ArtifactPrefix + (Entry{Repo: res.Repo}).Name()
		if filepath.Base(filepath.Dir(p)) != want {
			bad[filepath.Base(filepath.Dir(p))] = "result claims a repo other than the job that produced it"
			notes = append(notes, fmt.Sprintf("%s: rejected: result claims a different repo than its job", p))
			continue
		}
		if entryRepo != "" {
			if res.Repo != entryRepo {
				bad[filepath.Base(filepath.Dir(p))] = "result claims a connector other than this run's entry"
				notes = append(notes, fmt.Sprintf("%s: rejected: result is for a connector other than this run's entry", p))
				continue
			}
			if res.RunURL != runURL {
				bad[filepath.Base(filepath.Dir(p))] = "result carries a run_url other than this run's"
				notes = append(notes, fmt.Sprintf("%s: rejected: result is from a different run", p))
				continue
			}
		}
		found[res.Repo] = res
	}

	for _, e := range m {
		row := MatrixEntry{Repo: e.Repo, Commit: e.Commit, Suite: e.Suite, Blockers: []string{IntegrityGateBlocker, CrossEntryForgeryBlocker},
			Waived: []AppliedWaiver{}, WaiverNotes: []string{}, Delivery: e.Delivery, DeliveryNote: DeliveryNote(e), Sides: e.Sides, DestinationVerification: e.DestinationVerification}
		if ok, oc, why := e.Runnable(); !ok {
			row.Outcome, row.Reason = oc, why
		} else if res, ok := found[e.Repo]; ok {
			switch {
			case res.Commit != e.Commit || res.Suite != e.Suite:
				row.Outcome, row.Reason = OutcomeFail, "result does not match the manifest entry's commit or suite"
			default:
				r := res
				row.Outcome, row.Reason, row.Result = res.Outcome, res.Reason, &r
				if e.Delivery == DeliveryAtMostOnce && (res.Outcome == OutcomeAtMostOnce || res.Outcome == OutcomePass || res.Outcome == OutcomePassWaived) {
					// The manifest decides the category. A result claiming pass for an
					// at-most-once entry is re-derived, never shown as pass.
					row.Outcome, row.Reason, row.Waived = verifyAtMostOnce(res, e, ws, now)
				} else if res.Outcome == OutcomePassWaived {
					row.Outcome, row.Reason, row.Waived = verifyPassWaived(res, e, ws, now)
				} else if res.Outcome == OutcomeAtMostOnce {
					row.Outcome, row.Reason = OutcomeFail, "at-most-once claimed but the manifest entry does not declare delivery: at-most-once"
				}
				if row.Outcome == OutcomePass && len(res.SideAbsent) > 0 {
					row.Outcome, row.Reason = verifyPlainPassSides(res, e)
				}
				if e.DestinationVerification == DestinationUnverifiedNone && (row.Outcome == OutcomePass || row.Outcome == OutcomePassWaived) {
					// Fail closed: the destination test cannot observe delivery, so a
					// pass would claim evidence it does not have.
					row.Outcome, row.Reason, row.Waived = OutcomeSkipped, "destination not verified, so TestDestination_Write_Success is not evidence: "+Sanitize(e.DestinationVerificationReason)+"; not a pass", []AppliedWaiver{}
				}
				row.WaiverNotes = EvaluateWaivers(ws, e.Repo, e.Commit, res.SDKVersion, res.Tests, now).Notes
			}
		} else if why, ok := bad[ArtifactPrefix+e.Name()]; ok {
			row.Outcome, row.Reason = OutcomeFail, "result rejected by schema validation: "+why
		} else {
			row.Outcome, row.Reason = OutcomeInfraFail, "no result was produced for this entry (job crashed, was cancelled or never started)"
		}
		if row.Result == nil && len(row.WaiverNotes) == 0 {
			row.WaiverNotes = EvaluateWaivers(ws, e.Repo, e.Commit, "", nil, now).Notes
		}
		if row.WaiverNotes == nil {
			row.WaiverNotes = []string{}
		}
		mx.Entries = append(mx.Entries, row)
		mx.Counts[row.Outcome]++
	}
	for repo := range found {
		if _, ok := m.Find(repo); !ok {
			notes = append(notes, "ignored a result for a repository not in the manifest")
		}
	}
	return mx, notes, nil
}

// verifyPassWaived re-derives a pass-waived claim. It returns the outcome the
// row gets: pass-waived with the applied waivers, or skipped or fail with the reason.
func verifyPassWaived(res Result, e Entry, ws Waivers, now time.Time) (Outcome, string, []AppliedWaiver) {
	runRe, err := regexp.Compile(e.RunPattern())
	if err != nil {
		return OutcomeFail, "pass-waived claimed but the entry's run pattern does not compile", []AppliedWaiver{}
	}
	var tree []TestResult
	tops := map[string]bool{}
	for _, t := range res.Tests {
		if !strings.Contains(t.Name, "/") && runRe.MatchString(t.Name) {
			tops[t.Name] = true
		}
	}
	for _, t := range res.Tests {
		top, _, _ := strings.Cut(t.Name, "/")
		if tops[top] {
			tree = append(tree, t)
		}
	}
	ev := EvaluateWaivers(ws, e.Repo, e.Commit, res.SDKVersion, tree, now)
	u := partitionNonPass(tree, ev.Applied)
	var topNames []string
	finalTree := map[string]string{}
	for _, t := range tree {
		finalTree[t.Name] = t.Result
	}
	for t := range tops {
		topNames = append(topNames, t)
	}
	absent, why := claimedSideAbsent(res, e, topNames, finalTree)
	if why != "" {
		return OutcomeSkipped, "pass-waived claimed but " + why, []AppliedWaiver{}
	}
	u.skips = withoutNames(u.skips, absent)
	switch {
	case len(u.fails)+len(u.incomplete) > 0:
		return OutcomeFail, "pass-waived claimed but a failing test has no valid waiver: " + Sanitize(append(append([]string{}, u.fails...), u.incomplete...)[0]), []AppliedWaiver{}
	case len(u.skips) > 0:
		return OutcomeSkipped, "pass-waived claimed but a skipped test has no valid waiver: " + Sanitize(u.skips[0]), []AppliedWaiver{}
	case len(u.waivedSkips)+len(u.waivedFails) == 0:
		return OutcomeFail, "pass-waived claimed but no waiver covers any test", []AppliedWaiver{}
	}
	wantExit := 0
	if len(u.waivedFails) > 0 {
		wantExit = 1
	}
	for _, r := range res.Runs {
		if r.ExitCode != wantExit {
			return OutcomeFail, fmt.Sprintf("pass-waived claimed but a run exited with status %d, expected %d", r.ExitCode, wantExit), []AppliedWaiver{}
		}
	}
	got := appliedList(ev.Applied, append(append([]string{}, u.waivedSkips...), u.waivedFails...), tree)
	if len(got) != len(res.Waived) {
		return OutcomeFail, "pass-waived claimed but the result's waived list does not match the waivers on this branch", []AppliedWaiver{}
	}
	sort.Slice(res.Waived, func(i, j int) bool { return res.Waived[i].Test < res.Waived[j].Test })
	for i := range got {
		if got[i] != res.Waived[i] {
			return OutcomeFail, "pass-waived claimed but the result's waived list does not match the waivers on this branch", []AppliedWaiver{}
		}
	}
	return OutcomePassWaived, fmt.Sprintf("acceptance tests ran and passed except %d test(s) covered by reviewed waivers; not a pass", len(got)), got
}

// verifyAtMostOnce re-derives an at-most-once claim from the result's own test
// list, the manifest entry and the waivers on this branch. The row is
// at-most-once only if every non-pass is a skip inherent to at-most-once
// delivery for the result's SDK version (see inherentSkips) or a skip or
// failure covered by a valid waiver, the runs exited as that implies, and the
// result's waived list matches. Otherwise it is fail or skipped, with the reason.
func verifyAtMostOnce(res Result, e Entry, ws Waivers, now time.Time) (Outcome, string, []AppliedWaiver) {
	runRe, err := regexp.Compile(e.RunPattern())
	if err != nil {
		return OutcomeFail, "at-most-once claimed but the entry's run pattern does not compile", []AppliedWaiver{}
	}
	var tree []TestResult
	var tops []string
	topSet := map[string]bool{}
	for _, t := range res.Tests {
		if !strings.Contains(t.Name, "/") && runRe.MatchString(t.Name) {
			topSet[t.Name] = true
			tops = append(tops, t.Name)
		}
	}
	for _, t := range res.Tests {
		top, _, _ := strings.Cut(t.Name, "/")
		if topSet[top] {
			tree = append(tree, t)
		}
	}
	if len(tops) == 0 {
		return OutcomeFail, "at-most-once claimed but no acceptance test is in the result", []AppliedWaiver{}
	}
	final := map[string]string{}
	for _, t := range tree {
		final[t.Name] = t.Result
	}
	ev := EvaluateWaivers(ws, e.Repo, e.Commit, res.SDKVersion, tree, now)
	u := partitionNonPass(tree, ev.Applied)
	absent, why := claimedSideAbsent(res, e, tops, final)
	if why != "" {
		return OutcomeSkipped, "at-most-once claimed but " + why, []AppliedWaiver{}
	}
	u.skips = withoutNames(u.skips, absent)
	if len(u.fails)+len(u.incomplete) > 0 {
		return OutcomeFail, "at-most-once claimed but a test failed without a valid waiver: " + Sanitize(append(append([]string{}, u.fails...), u.incomplete...)[0]), []AppliedWaiver{}
	}
	if len(u.skips) > 0 {
		if ok, why := inherentSkips(res.SDKVersion, u.skips, tops, final); !ok {
			return OutcomeSkipped, "at-most-once claimed but a skipped test is neither inherent nor waived: " + Sanitize(why), []AppliedWaiver{}
		}
	}
	wantExit := 0
	if len(u.waivedFails) > 0 {
		wantExit = 1
	}
	for _, r := range res.Runs {
		if r.ExitCode != wantExit {
			return OutcomeFail, fmt.Sprintf("at-most-once claimed but a run exited with status %d, expected %d", r.ExitCode, wantExit), []AppliedWaiver{}
		}
	}
	got := appliedList(ev.Applied, append(append([]string{}, u.waivedSkips...), u.waivedFails...), tree)
	if len(got) != len(res.Waived) {
		return OutcomeFail, "at-most-once claimed but the result's waived list does not match the waivers on this branch", []AppliedWaiver{}
	}
	sort.Slice(res.Waived, func(i, j int) bool { return res.Waived[i].Test < res.Waived[j].Test })
	for i := range got {
		if got[i] != res.Waived[i] {
			return OutcomeFail, "at-most-once claimed but the result's waived list does not match the waivers on this branch", []AppliedWaiver{}
		}
	}
	reason := "acceptance tests ran and passed; the manifest declares at-most-once delivery, so the result is at-most-once, not pass"
	if len(u.skips) > 0 {
		reason = fmt.Sprintf("acceptance tests ran and passed except %d skip(s) inherent to at-most-once delivery (%s); not a pass", len(u.skips), Sanitize(strings.Join(u.skips, ", ")))
	}
	if e.DestinationVerification == DestinationUnverifiedNone {
		reason += "; destination not verified, so TestDestination_Write_Success is not evidence: " + Sanitize(e.DestinationVerificationReason)
	}
	return OutcomeAtMostOnce, reason, got
}

// claimedSideAbsent checks a result's side_absent claim against the manifest
// (trusted) and the result's own test list. The claim stands only when the
// manifest declares the connector one-sided, the SDK version has a cited suite,
// and the claimed set is exactly every absent-side test under every matching
// top-level test, each a skip. The SDK's exact skip message was checked by the
// runner against the test output; a result does not carry output, so this
// cannot re-check it, which is the same trust the rest of a result has.
// It returns the claimed set, or a reason the claim is refused.
func claimedSideAbsent(res Result, e Entry, tops []string, final map[string]string) (map[string]bool, string) {
	got := map[string]bool{}
	if len(res.SideAbsent) == 0 {
		return got, ""
	}
	if e.Sides != SidesSource && e.Sides != SidesDestination {
		return got, "side-absent skips are claimed but the manifest does not declare the connector one-sided"
	}
	suite, ok := SDKSuites[res.SDKVersion]
	if !ok {
		return got, "side-absent skips are claimed but there is no cited acceptance-suite list for conduit-connector-sdk " + Sanitize(res.SDKVersion)
	}
	names, _ := suite.absent(e.Sides)
	want := map[string]bool{}
	for _, top := range tops {
		for _, n := range names {
			if final[top+"/"+n] != "skip" {
				return got, "side-absent skips are claimed but " + Sanitize(top+"/"+n) + " is not a skip"
			}
			want[top+"/"+n] = true
		}
	}
	if len(want) != len(res.SideAbsent) {
		return got, "the side-absent list is not exactly every test of the absent side"
	}
	for _, n := range res.SideAbsent {
		if !want[n] {
			return got, "side-absent test " + Sanitize(n) + " is not a test of the absent side"
		}
		got[n] = true
	}
	return got, ""
}

// verifyPlainPassSides re-checks a plain pass that claims side-absent skips.
func verifyPlainPassSides(res Result, e Entry) (Outcome, string) {
	runRe, err := regexp.Compile(e.RunPattern())
	if err != nil {
		return OutcomeFail, "pass claimed but the entry's run pattern does not compile"
	}
	final := map[string]string{}
	var tops []string
	for _, t := range res.Tests {
		final[t.Name] = t.Result
		if !strings.Contains(t.Name, "/") && runRe.MatchString(t.Name) {
			tops = append(tops, t.Name)
		}
	}
	if _, why := claimedSideAbsent(res, e, tops, final); why != "" {
		return OutcomeFail, "pass claimed but " + why
	}
	return res.Outcome, res.Reason
}

// Summary renders the matrix as a Markdown table for the job summary. Every
// field that derives from a result is sanitized again here.
func (mx Matrix) Summary() string {
	var b strings.Builder
	b.WriteString("## Labs acceptance matrix\n\n")
	fmt.Fprintf(&b, "Manifest `%s`. Run: %s\n\n", mx.ManifestSHA256[:12], Sanitize(mx.RunURL))
	b.WriteString("**Nothing here is listable.** Blockers:\n\n")
	for _, bl := range mx.PublishBlockers {
		b.WriteString("- " + Sanitize(bl) + "\n")
	}
	b.WriteString("\n")
	b.WriteString("| Outcome | Count |\n| --- | --- |\n")
	for _, o := range AllOutcomes {
		if n := mx.Counts[o]; n > 0 {
			fmt.Fprintf(&b, "| %s | %d |\n", o, n)
		}
	}
	b.WriteString("\n| Connector | Suite | Outcome | Commit | SDK | Reason |\n| --- | --- | --- | --- | --- | --- |\n")
	for _, e := range mx.Entries {
		sdk := "-"
		if e.Result != nil {
			sdk = Sanitize(e.Result.SDKVersion)
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s |\n", Sanitize(strings.TrimPrefix(e.Repo, "conduitio-labs/conduit-connector-")),
			Sanitize(e.Suite), e.OutcomeLabel(), Sanitize(e.Commit[:min(12, len(e.Commit))]), sdk, Sanitize(e.Reason))
	}
	for _, e := range mx.Entries {
		if e.Delivery == DeliveryAtMostOnce {
			fmt.Fprintf(&b, "\n**%s delivery: at-most-once.** %s\n", Sanitize(strings.TrimPrefix(e.Repo, "conduitio-labs/conduit-connector-")), sanitizeN(e.DeliveryNote, MaxNote))
		}
		if len(e.Waived) > 0 {
			fmt.Fprintf(&b, "\n**%s waived tests** (a waiver is review evidence, not a pass):\n\n", Sanitize(strings.TrimPrefix(e.Repo, "conduitio-labs/conduit-connector-")))
			for _, w := range e.Waived {
				fmt.Fprintf(&b, "- %s (%s, expires %s): %s %s\n", Sanitize(w.Test), Sanitize(w.Result), Sanitize(w.Expires), Sanitize(w.Reason), Sanitize(w.Issue))
			}
		}
		if len(e.WaiverNotes) > 0 {
			fmt.Fprintf(&b, "\n**%s waivers that did not apply:**\n\n", Sanitize(strings.TrimPrefix(e.Repo, "conduitio-labs/conduit-connector-")))
			for _, n := range e.WaiverNotes {
				b.WriteString("- " + Sanitize(n) + "\n")
			}
		}
	}
	return b.String()
}
