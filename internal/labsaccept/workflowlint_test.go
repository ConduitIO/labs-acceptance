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

var shaPin = regexp.MustCompile(`^[^@\s]+@[0-9a-f]{40}$`)

// lintWorkflow enforces the isolation rules of this repository (design
// section 2): it runs untrusted third-party code, so it holds no secrets, no
// write tokens, and every action is pinned by full commit SHA.
//
// actions/cache is banned for one reason: a cache entry written by one run is
// restored by later runs, so it is the only channel by which code in one run
// could influence another. Artifacts are per run, and nothing else persists
// between runs. The setup-* actions cache by default, so they must turn it off.
func lintWorkflow(name string, data []byte) []string {
	var p []string
	add := func(f string, a ...any) { p = append(p, fmt.Sprintf("%s: %s", name, fmt.Sprintf(f, a...))) }
	if regexp.MustCompile(`(?i)\bsecrets\b\s*[.\[]|secrets:\s*inherit`).Match(data) {
		add("references secrets")
	}
	var wf map[string]any
	if err := yaml.Unmarshal(data, &wf); err != nil {
		return []string{name + ": not valid YAML: " + err.Error()}
	}
	on := wf["on"]
	if on == nil {
		on = wf[fmt.Sprint(true)] // YAML 1.1 reads a bare `on` key as true
	}
	for _, trig := range triggers(on) {
		switch trig {
		case "pull_request_target", "workflow_run", "issue_comment", "repository_dispatch":
			add("trigger %s is forbidden (it runs with a trusted context)", trig)
		}
	}
	checkPerms := func(where string, v any) {
		m, ok := v.(map[string]any)
		if !ok {
			add("%s: permissions must be an explicit map limited to contents: read", where)
			return
		}
		for k, val := range m {
			if k != "contents" || val != "read" {
				add("%s: permission %s: %v is not allowed", where, k, val)
			}
		}
	}
	if v, ok := wf["permissions"]; !ok {
		add("no top-level permissions block")
	} else {
		checkPerms("top level", v)
	}
	jobs, _ := wf["jobs"].(map[string]any)
	if len(jobs) == 0 {
		add("no jobs")
	}
	for jn, jv := range jobs {
		job, _ := jv.(map[string]any)
		if v, ok := job["permissions"]; ok {
			checkPerms("job "+jn, v)
		}
		if _, ok := job["environment"]; ok {
			add("job %s uses an environment (environments hold secrets and approvals)", jn)
		}
		if ro, ok := job["runs-on"]; ok && strings.Contains(strings.ToLower(fmt.Sprint(ro)), "self-hosted") {
			add("job %s runs on a self-hosted runner", jn)
		}
		if _, ok := job["timeout-minutes"]; !ok {
			add("job %s has no timeout-minutes", jn)
		}
		if u, ok := job["uses"].(string); ok && !shaPin.MatchString(u) && !strings.HasPrefix(u, "./") {
			add("job %s reusable workflow %q is not pinned by SHA", jn, u)
		}
		steps, _ := job["steps"].([]any)
		for i, sv := range steps {
			st, _ := sv.(map[string]any)
			u, _ := st["uses"].(string)
			if u == "" {
				continue
			}
			if !shaPin.MatchString(u) {
				add("job %s step %d: %q is not pinned by full commit SHA", jn, i, u)
			}
			act := strings.ToLower(strings.SplitN(u, "@", 2)[0])
			if strings.HasPrefix(act, "actions/cache") {
				add("job %s step %d: actions/cache is forbidden (it is the only channel that persists between runs)", jn, i)
			}
			with, _ := st["with"].(map[string]any)
			if strings.HasPrefix(act, "actions/setup-") {
				if c, ok := with["cache"]; !ok || fmt.Sprint(c) != "false" {
					add("job %s step %d: %s must set cache: false (it caches by default)", jn, i, act)
				}
			}
			if strings.HasPrefix(act, "actions/checkout") {
				if pc, ok := with["persist-credentials"]; !ok || fmt.Sprint(pc) != "false" {
					add("job %s step %d: checkout must set persist-credentials: false", jn, i)
				}
			}
		}
	}
	sort.Strings(p)
	return p
}

func triggers(on any) []string {
	switch v := on.(type) {
	case string:
		return []string{v}
	case []any:
		var out []string
		for _, x := range v {
			out = append(out, fmt.Sprint(x))
		}
		return out
	case map[string]any:
		var out []string
		for k := range v {
			out = append(out, k)
		}
		return out
	}
	return nil
}

func TestWorkflowsHonourIsolationRules(t *testing.T) {
	files, _ := filepath.Glob("../../.github/workflows/*.yml")
	more, _ := filepath.Glob("../../.github/workflows/*.yaml")
	files = append(files, more...)
	if len(files) == 0 {
		t.Fatal("no workflows found: the lint would pass vacuously")
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, prob := range lintWorkflow(filepath.Base(f), b) {
			t.Error(prob)
		}
	}
}

const okWorkflow = `
name: t
on: {pull_request: {}}
permissions:
  contents: read
jobs:
  j:
    runs-on: ubuntu-24.04
    timeout-minutes: 5
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with: {persist-credentials: false}
      - uses: actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5
        with: {go-version-file: go.mod, cache: false}
      - run: echo hi
`

func TestLintWorkflowRejectsViolations(t *testing.T) {
	if p := lintWorkflow("ok.yml", []byte(okWorkflow)); len(p) != 0 {
		t.Fatalf("clean workflow rejected: %v", p)
	}
	for name, repl := range map[string][2]string{
		"secret reference":      {"- run: echo hi", "- run: echo ${{ secrets.TOKEN }}"},
		"secrets inherit":       {"timeout-minutes: 5", "timeout-minutes: 5\n    secrets: inherit"},
		"pull_request_target":   {"on: {pull_request: {}}", "on: {pull_request_target: {}}"},
		"workflow_run":          {"on: {pull_request: {}}", "on: {workflow_run: {workflows: [x]}}"},
		"write permission":      {"contents: read", "contents: write"},
		"extra permission":      {"contents: read", "contents: read\n  statuses: write"},
		"id-token":              {"contents: read", "contents: read\n  id-token: write"},
		"job permissions widen": {"    timeout-minutes: 5", "    timeout-minutes: 5\n    permissions: {contents: write}"},
		"tag-pinned action":     {"actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1", "actions/checkout@v4"},
		"short-sha action":      {"actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1", "actions/checkout@3d3c42e"},
		"cache action":          {"- run: echo hi", "- uses: actions/cache@3d3c42e5aac5ba805825da76410c181273ba90b1"},
		"setup-go caches":       {"go-version-file: go.mod, cache: false", "go-version-file: go.mod"},
		"checkout keeps token":  {"with: {persist-credentials: false}", "with: {}"},
		"environment":           {"    timeout-minutes: 5", "    timeout-minutes: 5\n    environment: prod"},
		"self-hosted":           {"runs-on: ubuntu-24.04", "runs-on: [self-hosted, linux]"},
		"no timeout":            {"    timeout-minutes: 5\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			doc := strings.Replace(okWorkflow, repl[0], repl[1], 1)
			if doc == okWorkflow {
				t.Fatal("test replacement did not apply")
			}
			if p := lintWorkflow("bad.yml", []byte(doc)); len(p) == 0 {
				t.Fatal("violation not detected")
			}
		})
	}
	noPerms := strings.Replace(okWorkflow, "permissions:\n  contents: read\n", "", 1)
	if p := lintWorkflow("np.yml", []byte(noPerms)); len(p) == 0 {
		t.Fatal("missing permissions block not detected")
	}
}
