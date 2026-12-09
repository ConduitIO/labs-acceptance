package labsaccept

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

var runtimeChoice = regexp.MustCompile(`\$\{\{\s*(matrix|inputs|github\.event\.inputs)\b`)

var runsSuite = regexp.MustCompile(`labsaccept"?\s+run\b`)

// lintEntryRuns enforces the per-run structure (design section 2, review of
// PR 2): connector code runs only in a workflow dedicated to one entry, that
// entry is a literal, the test step is bracketed by a snapshot and a sweep, and
// nothing that holds a token runs before the sweep has proven the runner clean.
// files maps a workflow file name to its content.
func lintEntryRuns(files map[string][]byte, m Manifest) []string {
	var p []string
	add := func(f, format string, a ...any) { p = append(p, f+": "+fmt.Sprintf(format, a...)) }
	have := map[string]bool{}
	for fn, data := range files {
		var wf map[string]any
		if err := yaml.Unmarshal(data, &wf); err != nil {
			add(fn, "not valid YAML")
			continue
		}
		jobs, _ := wf["jobs"].(map[string]any)
		var testSteps int
		for _, jv := range jobs {
			job, _ := jv.(map[string]any)
			for _, sv := range asSlice(job["steps"]) {
				st, _ := sv.(map[string]any)
				if r, _ := st["run"].(string); runsSuite.MatchString(r) {
					testSteps++
				}
			}
		}
		if testSteps == 0 {
			if strings.HasPrefix(fn, "entry-") {
				add(fn, "an entry workflow must run the acceptance suite")
			}
			continue
		}
		if !strings.HasPrefix(fn, "entry-") || !strings.HasSuffix(fn, ".yml") {
			add(fn, "connector code may run only in an entry-<name>.yml workflow")
			continue
		}
		if testSteps != 1 {
			add(fn, "an entry workflow must run the suite exactly once, found %d", testSteps)
		}
		text := string(data)
		if loc := runtimeChoice.FindString(text); loc != "" {
			add(fn, "uses %q: the entry must not be chosen at run time", loc)
		}
		if on, _ := wf["on"].(map[string]any); on != nil {
			if wd, ok := on["workflow_dispatch"].(map[string]any); ok && wd["inputs"] != nil {
				add(fn, "workflow_dispatch must take no inputs")
			}
		}
		env, _ := wf["env"].(map[string]any)
		repo, _ := env["ENTRY_REPO"].(string)
		e, ok := m.Find(repo)
		switch {
		case repo == "" || strings.Contains(repo, "${{"):
			add(fn, "env ENTRY_REPO must be a literal repository")
			continue
		case !ok:
			add(fn, "ENTRY_REPO %q is not in the manifest", repo)
			continue
		case fn != EntryWorkflowName(e):
			add(fn, "file name does not match its entry (want %s)", EntryWorkflowName(e))
		}
		if ok, _, _ := e.Runnable(); !ok {
			add(fn, "entry %s is not runnable and must have no workflow", repo)
		}
		have[fn] = true
		if names := fmt.Sprint(env["ENTRY_NAME"]); names != e.Name() {
			add(fn, "env ENTRY_NAME %q does not match the entry (%s)", names, e.Name())
		}
		if len(jobs) != 2 || jobs["run"] == nil || jobs["aggregate"] == nil {
			add(fn, "jobs must be exactly run and aggregate")
			continue
		}
		for jn, jv := range jobs {
			if _, ok := jv.(map[string]any)["strategy"]; ok {
				add(fn, "job %s has a strategy: one run per entry, no matrix", jn)
			}
		}
		runJob, _ := jobs["run"].(map[string]any)
		steps := asSlice(runJob["steps"])
		idx := func(pred func(map[string]any) bool) int {
			for i, sv := range steps {
				if st, _ := sv.(map[string]any); pred(st) {
					return i
				}
			}
			return -1
		}
		runStr := func(st map[string]any) string { s, _ := st["run"].(string); return s }
		iSnap := idx(func(st map[string]any) bool { return strings.Contains(runStr(st), "sandbox snapshot") })
		iTest := idx(func(st map[string]any) bool { return runsSuite.MatchString(runStr(st)) })
		iSweep := idx(func(st map[string]any) bool { return strings.Contains(runStr(st), "sandbox sweep") })
		iUp := idx(func(st map[string]any) bool {
			u, _ := st["uses"].(string)
			return strings.HasPrefix(u, "actions/upload-artifact@")
		})
		if iSnap < 0 || iTest < 0 || iSweep < 0 || iUp < 0 || !(iSnap < iTest && iSweep == iTest+1 && iUp == iSweep+1) {
			add(fn, "run job needs, in order and adjacent at the end: sandbox snapshot, the suite, sandbox sweep, upload-artifact (got %d,%d,%d,%d)", iSnap, iTest, iSweep, iUp)
			continue
		}
		test, sweep, up := steps[iTest].(map[string]any), steps[iSweep].(map[string]any), steps[iUp].(map[string]any)
		if !strings.Contains(runStr(test), "env -i ") {
			add(fn, "the suite must start under env -i")
		}
		if !strings.Contains(runStr(test), `--repo "$ENTRY_REPO"`) {
			add(fn, `the suite must run --repo "$ENTRY_REPO"`)
		}
		if sweep["id"] != "sweep" || fmt.Sprint(sweep["if"]) != "always()" {
			add(fn, "the sweep step must have id: sweep and if: always()")
		}
		if cond := fmt.Sprint(up["if"]); !strings.Contains(cond, "steps.sweep.outcome == 'success'") {
			add(fn, "upload-artifact must be conditional on the sweep having succeeded")
		}
		if w, _ := up["with"].(map[string]any); fmt.Sprint(w["name"]) != "result-"+e.Name() {
			add(fn, "uploaded artifact must be named result-%s", e.Name())
		}
		agg, _ := jobs["aggregate"].(map[string]any)
		var aggOK bool
		for _, sv := range asSlice(agg["steps"]) {
			if st, _ := sv.(map[string]any); strings.Contains(runStr(st), `aggregate`) && strings.Contains(runStr(st), `--entry "$ENTRY_REPO"`) {
				aggOK = true
			}
		}
		if !aggOK {
			add(fn, `aggregate must run with --entry "$ENTRY_REPO"`)
		}
		if want := RenderEntryWorkflow(e); string(data) != want {
			add(fn, "differs from the generator output; run `go run ./cmd/labsaccept workflows`")
		}
	}
	for _, e := range m {
		if ok, _, _ := e.Runnable(); ok && !have[EntryWorkflowName(e)] {
			add(EntryWorkflowName(e), "missing: runnable entry %s has no workflow of its own", e.Repo)
		}
	}
	sort.Strings(p)
	return p
}

func asSlice(v any) []any { s, _ := v.([]any); return s }

func loadRepoWorkflows(t *testing.T) (map[string][]byte, Manifest) {
	t.Helper()
	m, err := LoadManifest("../../manifest.yaml")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	paths, _ := filepath.Glob("../../.github/workflows/*.yml")
	for _, f := range paths {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		files[filepath.Base(f)] = b
	}
	if len(files) == 0 {
		t.Fatal("no workflows found")
	}
	return files, m
}

func TestWorkflowsRunOneEntryPerRun(t *testing.T) {
	files, m := loadRepoWorkflows(t)
	for _, prob := range lintEntryRuns(files, m) {
		t.Error(prob)
	}
}

func TestEntryRunLintRejectsViolations(t *testing.T) {
	m, err := LoadManifest("../../manifest.yaml")
	if err != nil {
		t.Fatal(err)
	}
	e := m[0]
	good := RenderEntryWorkflow(e)
	name := EntryWorkflowName(e)
	generated := map[string][]byte{}
	for _, x := range m {
		if ok, _, _ := x.Runnable(); ok {
			generated[EntryWorkflowName(x)] = []byte(RenderEntryWorkflow(x))
		}
	}
	if p := lintEntryRuns(generated, m); len(p) != 0 {
		t.Fatalf("generated workflows rejected: %v", p)
	}
	for label, repl := range map[string][2]string{
		"matrix over entries":       {"    timeout-minutes: 60\n    steps:", "    timeout-minutes: 60\n    strategy:\n      matrix: {x: [1]}\n    steps:"},
		"dispatch input":            {"  workflow_dispatch:\n", "  workflow_dispatch:\n    inputs: {entry: {}}\n"},
		"entry from inputs":         {`--repo "$ENTRY_REPO"`, `--repo "${{ inputs.entry }}"`},
		"other entry hardcoded":     {`--repo "$ENTRY_REPO"`, `--repo conduitio-labs/conduit-connector-other`},
		"no env -i":                 {"env -i PATH", "PATH"},
		"no sweep":                  {"sandbox sweep", "sandbox nothing"},
		"sweep not always":          {"        id: sweep\n        if: always()\n", "        id: sweep\n"},
		"upload ignores sweep":      {"if: always() && steps.sweep.outcome == 'success'", "if: always()"},
		"no snapshot":               {"sandbox snapshot", "sandbox nothing"},
		"aggregate without --entry": {`--entry "$ENTRY_REPO" `, ""},
		"wrong artifact name":       {"name: result-" + e.Name(), "name: result-other"},
		"entry not literal":         {"ENTRY_REPO: " + e.Repo, "ENTRY_REPO: ${{ github.event.repository.name }}"},
		"drift from generator":      {"retention-days: 30\n", "retention-days: 90\n"},
	} {
		t.Run(label, func(t *testing.T) {
			doc := strings.Replace(good, repl[0], repl[1], 1)
			if doc == good {
				t.Fatal("replacement did not apply")
			}
			if p := lintEntryRuns(with(generated, name, doc), m); len(p) == 0 {
				t.Fatal("violation not detected")
			}
		})
	}
	t.Run("missing workflow for a runnable entry", func(t *testing.T) {
		if p := lintEntryRuns(without(generated, EntryWorkflowName(m[1])), m); len(p) == 0 {
			t.Fatal("not detected")
		}
	})
	t.Run("suite in a shared workflow", func(t *testing.T) {
		shared := strings.Replace(good, "name: entry-"+e.Name(), "name: matrix", 1)
		if p := lintEntryRuns(with(without(generated, name), "matrix.yml", shared), m); len(p) == 0 {
			t.Fatal("not detected")
		}
	})
}

// with returns a copy of files with name set to doc.
func with(files map[string][]byte, name, doc string) map[string][]byte {
	c := map[string][]byte{}
	for k, v := range files {
		c[k] = v
	}
	c[name] = []byte(doc)
	return c
}

// without returns a copy of files with name removed.
func without(files map[string][]byte, name string) map[string][]byte {
	c := map[string][]byte{}
	for k, v := range files {
		if k != name {
			c[k] = v
		}
	}
	return c
}
