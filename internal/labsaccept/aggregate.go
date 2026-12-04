package labsaccept

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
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

// MatrixEntry is one connector's row in the aggregate.
type MatrixEntry struct {
	Repo     string   `json:"repo"`
	Commit   string   `json:"commit"`
	Suite    string   `json:"suite"`
	Outcome  Outcome  `json:"outcome"`
	Reason   string   `json:"reason"`
	Listable bool     `json:"listable"`
	Blockers []string `json:"blockers"`
	// Result is the validated per-connector evidence; nil when the outcome was
	// decided without a run (needs-secrets, pending, no result produced).
	Result *Result `json:"result,omitempty"`
}

// Matrix is the aggregate over a manifest and a directory of results.
type Matrix struct {
	SchemaVersion  int             `json:"schema_version"`
	GeneratedAt    string          `json:"generated_at"`
	ManifestSHA256 string          `json:"manifest_sha256"`
	RunURL         string          `json:"run_url"`
	Counts         map[Outcome]int `json:"counts"`
	Entries        []MatrixEntry   `json:"entries"`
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
	sum := sha256.Sum256(manifestBytes)
	mx := Matrix{SchemaVersion: MatrixSchemaVersion, GeneratedAt: now.UTC().Format(time.RFC3339),
		ManifestSHA256: hex.EncodeToString(sum[:]), RunURL: runURL, Counts: map[Outcome]int{}, Entries: []MatrixEntry{}}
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
		found[res.Repo] = res
	}

	for _, e := range m {
		row := MatrixEntry{Repo: e.Repo, Commit: e.Commit, Suite: e.Suite, Blockers: []string{IntegrityGateBlocker}}
		if ok, oc, why := e.Runnable(); !ok {
			row.Outcome, row.Reason = oc, why
		} else if res, ok := found[e.Repo]; ok {
			switch {
			case res.Commit != e.Commit || res.Suite != e.Suite:
				row.Outcome, row.Reason = OutcomeFail, "result does not match the manifest entry's commit or suite"
			default:
				r := res
				row.Outcome, row.Reason, row.Result = res.Outcome, res.Reason, &r
			}
		} else if why, ok := bad[ArtifactPrefix+e.Name()]; ok {
			row.Outcome, row.Reason = OutcomeFail, "result rejected by schema validation: "+why
		} else {
			row.Outcome, row.Reason = OutcomeInfraFail, "no result was produced for this entry (job crashed, was cancelled or never started)"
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

// Summary renders the matrix as a Markdown table for the job summary. Every
// field that derives from a result is sanitized again here.
func (mx Matrix) Summary() string {
	var b strings.Builder
	b.WriteString("## Labs acceptance matrix\n\n")
	fmt.Fprintf(&b, "Manifest `%s`. Run: %s\n\n", mx.ManifestSHA256[:12], Sanitize(mx.RunURL))
	b.WriteString("**Nothing here is listable.** " + IntegrityGateBlocker + ".\n\n")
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
			Sanitize(e.Suite), e.Outcome, Sanitize(e.Commit[:min(12, len(e.Commit))]), sdk, Sanitize(e.Reason))
	}
	return b.String()
}
