package labsaccept

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
)

// RunOptions configures one RunEntry call.
type RunOptions struct {
	// BaseURL is prefixed to the repo to clone. Default "https://github.com/".
	BaseURL string
	// AllowFileProtocol permits file:// and path clones. Tests only; never set in CI.
	AllowFileProtocol bool
	// WorkDir is an existing directory for the checkout and binaries. Default: a new temp dir, removed after.
	WorkDir string
	// RunURL is recorded in the result. CI sets it to this repository's run URL.
	RunURL string
	// Runs is how many consecutive executions must agree for a pass. Default 2.
	Runs int
	// ComposeProject is the unique compose project name. Default "labsacc-<name>-<pid>".
	ComposeProject string
	// RemoveImages passes --rmi all to compose down. For local runs on tight disks.
	RemoveImages bool
	// RunnerVersion is recorded in the result.
	RunnerVersion string
	// Waivers are the reviewed waivers from waivers.yaml. Empty means none.
	Waivers Waivers
	// Now is the clock used to expire waivers. Default time.Now.
	Now func() time.Time
	// Logf receives progress lines. Default: discarded.
	Logf func(format string, args ...any)
}

func (o *RunOptions) defaults(e Entry) {
	if o.BaseURL == "" {
		o.BaseURL = "https://github.com/"
	}
	if o.Runs <= 0 {
		o.Runs = 2
	}
	if o.ComposeProject == "" {
		o.ComposeProject = fmt.Sprintf("labsacc-%s-%d", regexp.MustCompile(`[^a-z0-9]`).ReplaceAllString(e.Name(), ""), os.Getpid())
	}
	if o.RunnerVersion == "" {
		o.RunnerVersion = "dev"
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
}

// maxOutput caps the test binary's combined output so a hostile test cannot fill the disk.
const maxOutput = 64 << 20

// RunEntry runs one manifest entry end to end and always returns a Result with
// a non-pass outcome on any problem. The only error returned is a failure to
// set up the runner's own working directory, which the caller must record as
// infra-failed.
//
// Fail closed: a clone that does not land on the pinned SHA, a build error, a
// compose failure, a timeout, a missing binary and an unparseable event stream
// each produce a non-pass outcome. Dependencies are never bumped (-mod=readonly).
func RunEntry(ctx context.Context, e Entry, o RunOptions) (Result, error) {
	o.defaults(e)
	res := Result{
		SchemaVersion: ResultSchemaVersion, Repo: e.Repo, Commit: e.Commit, Suite: e.Suite, System: e.System,
		SDKVersion: "none", CommonsVersion: "none",
		AcceptanceSuite: AcceptanceSuite{Level: e.Suite},
		Runs:            []RunRecord{}, Tests: []TestResult{}, Skips: []string{}, SideAbsent: []string{}, FakeIndicators: []string{}, ImageDigests: []ImageDigest{},
		Waived: []AppliedWaiver{},
		RunURL: o.RunURL, RanAt: time.Now().UTC().Format(time.RFC3339), RunnerVersion: o.RunnerVersion,
	}
	fail := func(oc Outcome, format string, a ...any) (Result, error) {
		res.Outcome, res.Reason = oc, Sanitize(fmt.Sprintf(format, a...))
		return res, nil
	}
	if probs := e.Lint(); len(probs) > 0 {
		return fail(OutcomeBuildFail, "entry does not lint: %s", probs[0])
	}
	if ok, oc, why := e.Runnable(); !ok {
		return fail(oc, "%s", why)
	}

	work := o.WorkDir
	if work == "" {
		d, err := os.MkdirTemp("", "labsacc-*")
		if err != nil {
			return res, fmt.Errorf("creating work dir: %w", err)
		}
		defer os.RemoveAll(d)
		work = d
	}
	src := filepath.Join(work, "src")
	runHome := filepath.Join(work, "home")
	runTmp := filepath.Join(work, "tmp")
	for _, d := range []string{src, runHome, runTmp} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return res, fmt.Errorf("creating %s: %w", d, err)
		}
	}

	// Checkout the pinned SHA and verify it landed there.
	if err := checkout(ctx, src, o, e); err != nil {
		return fail(OutcomeBuildFail, "cannot check out pinned commit: %v", err)
	}

	buildEnv := buildEnvironment()
	goMod, _ := os.ReadFile(filepath.Join(src, "go.mod"))
	res.SDKVersion = modVersion(goMod, "github.com/conduitio/conduit-connector-sdk")
	res.CommonsVersion = modVersion(goMod, "github.com/conduitio/conduit-commons")
	res.GoDirective = goDirective(goMod)
	res.AcceptanceSuite.Revision = "sdk@" + res.SDKVersion
	if out, err := runCmd(ctx, src, buildEnv, 1<<16, "go", "env", "GOVERSION"); err == nil {
		res.GoToolchain = Sanitize(strings.TrimSpace(string(out)))
	}

	pkgDir := filepath.Join(src, filepath.FromSlash(e.PackageDir()))
	if st, err := os.Stat(pkgDir); err != nil || !st.IsDir() {
		return fail(OutcomeBuildFail, "package directory %q does not exist at the pinned commit", e.PackageDir())
	}
	res.FakeIndicators = fakeIndicators(pkgDir)

	// Compile the test binary ourselves, so the process we run is the one we hashed.
	bin := filepath.Join(work, "acceptance.test")
	bctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	out, err := runCmd(bctx, src, buildEnv, 1<<20, "go", "test", "-c", "-trimpath", "-mod=readonly", "-o", bin, "./"+e.PackageDir())
	cancel()
	if err != nil {
		return fail(OutcomeBuildFail, "go test -c failed: %s", firstLine(out, err))
	}
	if _, err := os.Stat(bin); err != nil {
		return fail(OutcomeNoTest, "package %q has no test files, so no test binary was built", e.PackageDir())
	}
	// The SDK version that decides which waivers are allowed comes from the build,
	// not from go.mod text: a replace directive makes the text lie. go version -m
	// has no dependency lines for test binaries, so ask go list for the module of
	// every package the test binary links.
	built, err := builtSDKVersion(ctx, src, buildEnv, e.PackageDir())
	if err != nil {
		return fail(OutcomeBuildFail, "cannot determine the SDK version from the build: %v", err)
	}
	if built != "none" && built != res.SDKVersion {
		return fail(OutcomeBuildFail, "go.mod requires conduit-connector-sdk %s but the build uses %s", res.SDKVersion, built)
	}
	res.SDKVersion = built
	res.AcceptanceSuite.Revision = "sdk@" + built

	sum, err := fileSHA256(bin)
	if err != nil {
		return fail(OutcomeBuildFail, "hashing test binary: %v", err)
	}
	res.BinarySHA256 = sum

	if err := dockerAvailable(ctx); err != nil && e.Services == ServicesCompose {
		return fail(OutcomeInfraFail, "docker is unavailable: %v", err)
	}
	if e.Services == ServicesCompose {
		cf := filepath.Join(src, filepath.FromSlash(e.ComposeFile))
		if _, err := os.Stat(cf); err != nil {
			return fail(OutcomeBuildFail, "compose file %q does not exist at the pinned commit", e.ComposeFile)
		}
		defer composeDown(o, cf)
		o.Logf("compose up %s", o.ComposeProject)
		uctx, ucancel := context.WithTimeout(ctx, 12*time.Minute)
		upArgs := append([]string{"compose", "-p", o.ComposeProject, "-f", cf, "up", "--quiet-pull", "-d", "--wait", "--wait-timeout", "600"}, e.ComposeServices...)
		out, err := runCmd(uctx, filepath.Dir(cf), dockerEnvironment(), 1<<20, "docker", upArgs...)
		ucancel()
		if err != nil {
			return fail(OutcomeBuildFail, "services failed to start: %s", firstLine(out, err))
		}
		res.ImageDigests = imageDigests(ctx, o.ComposeProject)
	}

	runRe := regexp.MustCompile(e.RunPattern())
	var last Classification
	for i := 1; i <= o.Runs; i++ {
		o.Logf("run %d/%d", i, o.Runs)
		rec, c := execute(ctx, bin, pkgDir, runHome, runTmp, work, e, runRe, WaiverContext{Connector: e.Repo, SHA: e.Commit, SDKVersion: res.SDKVersion, Waivers: o.Waivers, Now: o.Now(), Delivery: e.Delivery, Sides: e.Sides, DestinationUnverified: destUnverified(e)})
		res.Runs = append(res.Runs, rec)
		last = c
		if !c.Outcome.passLike() {
			break
		}
	}
	res.Tests, res.Skips, res.SideAbsent = last.Tests, last.Skips, last.SideAbsent
	if res.SideAbsent == nil {
		res.SideAbsent = []string{}
	}
	res.Waived = last.Waived
	if res.Waived == nil {
		res.Waived = []AppliedWaiver{}
	}
	if res.Tests == nil {
		res.Tests = []TestResult{}
	}
	if res.Skips == nil {
		res.Skips = []string{}
	}
	if len(res.Tests) > MaxTests {
		res.Tests = res.Tests[:MaxTests]
	}
	if len(res.Skips) > MaxTests {
		res.Skips = res.Skips[:MaxTests]
	}
	for i := range res.Tests {
		res.Tests[i].Name = Sanitize(res.Tests[i].Name)
	}
	for i := range res.Skips {
		res.Skips[i] = Sanitize(res.Skips[i])
	}

	// Repeatable: a pass on run 1 and a non-pass later is flaky, not a pass.
	outcome, reason := last.Outcome, last.Reason
	if len(res.Runs) > 1 && (!last.Outcome.passLike() || res.Runs[0].Outcome != last.Outcome) {
		outcome, reason = OutcomeFlaky, fmt.Sprintf("run 1 was %s, run %d was %s: %s", res.Runs[0].Outcome, len(res.Runs), last.Outcome, last.Reason)
	}
	if outcome != last.Outcome {
		res.Waived = []AppliedWaiver{}
	}
	if outcome.passLike() {
		switch {
		case e.System == SystemFake:
			outcome, reason = OutcomeFake, "manifest declares the system as a fake; a fake is not the real system"
		case len(res.FakeIndicators) > 0:
			outcome, reason = OutcomeFake, "manifest declares a real system but the test package imports a fake: "+strings.Join(res.FakeIndicators, ", ")
		}
	}
	if outcome != OutcomePassWaived && outcome != OutcomeAtMostOnce {
		res.Waived = []AppliedWaiver{}
	}
	return fail(outcome, "%s", reason)
}

// destUnverified is the manifest's reason the destination test is not evidence,
// or "" when the destination is verified.
func destUnverified(e Entry) string {
	if e.DestinationVerification == DestinationUnverifiedNone {
		return e.DestinationVerificationReason
	}
	return ""
}

func execute(ctx context.Context, bin, pkgDir, home, tmp, work string, e Entry, runRe *regexp.Regexp, wc WaiverContext) (RunRecord, Classification) {
	start := time.Now()
	rctx, cancel := context.WithTimeout(ctx, e.TimeoutDuration())
	defer cancel()
	outPath := filepath.Join(work, "run.out")
	f, err := os.Create(outPath)
	if err != nil {
		return RunRecord{Outcome: OutcomeInfraFail, ExitCode: -1}, Classification{Outcome: OutcomeInfraFail, Reason: "cannot create output file"}
	}
	defer f.Close()
	cw := &capWriter{w: f, max: maxOutput, cancel: cancel}
	cmd := exec.CommandContext(rctx, bin, "-test.v=test2json", "-test.count=1", "-test.run", e.RunPattern())
	cmd.Dir = pkgDir
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + tmp, "LANG=C.UTF-8"}, e.EnvList()...)
	cmd.Stdout, cmd.Stderr = cw, cw
	killGroup(cmd)
	runErr := cmd.Run()
	exit := Exit{}
	var ee *exec.ExitError
	switch {
	case runErr == nil:
	case errors.As(runErr, &ee):
		exit.Code = ee.ExitCode()
	default:
		exit.Code = -1
	}
	if errors.Is(rctx.Err(), context.DeadlineExceeded) {
		exit.TimedOut = true
	}
	rec := RunRecord{ExitCode: exit.Code, DurationMS: time.Since(start).Milliseconds()}
	if cw.overflow {
		rec.Outcome = OutcomeFail
		return rec, Classification{Outcome: OutcomeFail, Reason: fmt.Sprintf("test output exceeded %d bytes", maxOutput)}
	}
	if runErr != nil && exit.Code == -1 && !exit.TimedOut {
		rec.Outcome = OutcomeFail
		return rec, Classification{Outcome: OutcomeFail, Reason: "test binary could not be executed: " + Sanitize(runErr.Error())}
	}
	// Convert the binary's text output with test2json; a failure here is a fail.
	in, err := os.Open(outPath)
	if err != nil {
		rec.Outcome = OutcomeFail
		return rec, Classification{Outcome: OutcomeFail, Reason: "cannot reopen test output"}
	}
	defer in.Close()
	var js bytes.Buffer
	t2j := exec.Command("go", "tool", "test2json", "-p", "labs/"+e.Name())
	t2j.Dir = work
	t2j.Env = buildEnvironment()
	t2j.Stdin, t2j.Stdout = in, &js
	if err := t2j.Run(); err != nil {
		rec.Outcome = OutcomeFail
		return rec, Classification{Outcome: OutcomeFail, Reason: "test2json failed: " + Sanitize(err.Error())}
	}
	evs, err := ParseEvents(&js)
	if err != nil {
		rec.Outcome = OutcomeFail
		return rec, Classification{Outcome: OutcomeFail, Reason: Sanitize(err.Error())}
	}
	c := ClassifyWithWaivers(evs, exit, runRe, wc)
	rec.Outcome = c.Outcome
	rec.Total, rec.Passed, rec.Skipped, rec.Failed = c.Counts()
	return rec, c
}

type capWriter struct {
	w        io.Writer
	n, max   int64
	overflow bool
	cancel   context.CancelFunc
}

func (c *capWriter) Write(p []byte) (int, error) {
	if c.overflow {
		return len(p), nil
	}
	if c.n+int64(len(p)) > c.max {
		c.overflow = true
		c.cancel()
		return len(p), nil
	}
	c.n += int64(len(p))
	return c.w.Write(p)
}

func killGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = 10 * time.Second
}

func checkout(ctx context.Context, dir string, o RunOptions, e Entry) error {
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}
	if !o.AllowFileProtocol {
		if !strings.HasPrefix(o.BaseURL, "https://") {
			return fmt.Errorf("clone base URL must be https")
		}
		env = append(env, "GIT_ALLOW_PROTOCOL=https")
	}
	url := strings.TrimRight(o.BaseURL, "/") + "/" + e.Repo
	git := func(args ...string) ([]byte, error) {
		cctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		return runCmd(cctx, dir, env, 1<<16, "git", args...)
	}
	if out, err := git("init", "-q"); err != nil {
		return fmt.Errorf("git init: %s", firstLine(out, err))
	}
	fetch := []string{"-c", "advice.detachedHead=false"}
	if o.AllowFileProtocol {
		fetch = append(fetch, "-c", "protocol.file.allow=always")
	}
	fetch = append(fetch, "fetch", "-q", "--depth", "1", url, e.Commit)
	if out, err := git(fetch...); err != nil {
		return fmt.Errorf("git fetch of %s failed (force-pushed, deleted, transferred or archived?): %s", e.Commit, firstLine(out, err))
	}
	if out, err := git("checkout", "-q", "--detach", "FETCH_HEAD"); err != nil {
		return fmt.Errorf("git checkout: %s", firstLine(out, err))
	}
	out, err := git("rev-parse", "HEAD")
	if err != nil {
		return fmt.Errorf("git rev-parse: %s", firstLine(out, err))
	}
	if got := strings.TrimSpace(string(out)); got != e.Commit {
		return fmt.Errorf("checked out %s, not the pinned %s", got, e.Commit)
	}
	return nil
}

func buildEnvironment() []string {
	// GOWORK=off: a go.work in the connector repository must not redirect any module.
	env := []string{"GOFLAGS=-mod=readonly", "GOWORK=off", "GIT_TERMINAL_PROMPT=0"}
	for _, k := range []string{"PATH", "HOME", "GOPATH", "GOMODCACHE", "GOCACHE", "GOTOOLCHAIN", "GOPROXY", "GONOSUMDB", "GOSUMDB", "TMPDIR", "CGO_ENABLED", "GOROOT", "SSL_CERT_FILE"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

func dockerEnvironment() []string {
	var env []string
	for _, k := range []string{"PATH", "HOME", "DOCKER_HOST", "DOCKER_CONFIG", "DOCKER_CONTEXT", "XDG_RUNTIME_DIR", "TMPDIR"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

func dockerAvailable(ctx context.Context) error {
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := runCmd(cctx, "", dockerEnvironment(), 1<<16, "docker", "info", "--format", "{{.ServerVersion}}")
	if err != nil {
		return errors.New(firstLine(out, err))
	}
	return nil
}

func composeDown(o RunOptions, composeFile string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	args := []string{"compose", "-p", o.ComposeProject, "-f", composeFile, "down", "-v", "--remove-orphans"}
	if o.RemoveImages {
		args = append(args, "--rmi", "all")
	}
	if out, err := runCmd(ctx, filepath.Dir(composeFile), dockerEnvironment(), 1<<16, "docker", args...); err != nil {
		o.Logf("compose down: %s", firstLine(out, err))
	}
}

func imageDigests(ctx context.Context, project string) []ImageDigest {
	cctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	env := dockerEnvironment()
	out, err := runCmd(cctx, "", env, 1<<16, "docker", "ps", "-a", "-q", "--filter", "label=com.docker.compose.project="+project)
	if err != nil {
		return []ImageDigest{}
	}
	seen := map[string]bool{}
	ims := []ImageDigest{}
	for _, id := range strings.Fields(string(out)) {
		o, err := runCmd(cctx, "", env, 1<<16, "docker", "inspect", "--format", "{{.Config.Image}} {{.Image}}", id)
		if err != nil {
			continue
		}
		f := strings.Fields(string(o))
		if len(f) != 2 || seen[f[1]] {
			continue
		}
		seen[f[1]] = true
		d := ImageDigest{Image: Sanitize(f[0]), ID: Sanitize(f[1])}
		if o, err := runCmd(cctx, "", env, 1<<16, "docker", "image", "inspect", "--format", "{{json .RepoDigests}}", f[1]); err == nil {
			var rds []string
			if json.Unmarshal(bytes.TrimSpace(o), &rds) == nil && len(rds) > 0 {
				d.RepoDigest = Sanitize(rds[0])
			}
		}
		ims = append(ims, d)
	}
	sort.Slice(ims, func(i, j int) bool { return ims[i].ID < ims[j].ID })
	return ims
}

var fakeLibs = []string{"alicebob/miniredis", "DATA-DOG/go-sqlmock", "sqlmock"}

// fakeIndicators scans the test files of the acceptance package for imports of
// known in-memory fakes. It is a cross-check on the manifest's system
// declaration, not the definition of "real".
func fakeIndicators(pkgDir string) []string {
	ents, err := os.ReadDir(pkgDir)
	if err != nil {
		return []string{}
	}
	found := map[string]bool{}
	for _, en := range ents {
		if en.IsDir() || !strings.HasSuffix(en.Name(), "_test.go") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(pkgDir, en.Name()))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(b), "\n") {
			t := strings.TrimSpace(line)
			if !strings.Contains(t, `"`) {
				continue
			}
			for _, lib := range fakeLibs {
				if strings.Contains(t, lib) && (strings.HasPrefix(t, `"`) || strings.HasPrefix(t, "import") || strings.Contains(t, ` "`)) {
					found[Sanitize(en.Name()+" imports "+lib)] = true
				}
			}
		}
	}
	out := []string{}
	for k := range found {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func modVersion(goMod []byte, module string) string {
	re := regexp.MustCompile(`(?m)^\s*(?:require\s+)?` + regexp.QuoteMeta(module) + `\s+(v[^\s/]+)`)
	if m := re.FindSubmatch(goMod); m != nil {
		return string(m[1])
	}
	return "none"
}

const sdkModule = "github.com/conduitio/conduit-connector-sdk"

// builtSDKVersion is a variable so a test can stand in for a build that links
// the real SDK, which needs the network.
var builtSDKVersion = goListSDKVersion

func goListSDKVersion(ctx context.Context, src string, env []string, pkg string) (string, error) {
	lctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	out, err := runCmd(lctx, src, env, 1<<22, "go", "list", "-deps", "-test", "-mod=readonly",
		"-f", "{{with .Module}}{{.Path}}\t{{.Version}}\t{{with .Replace}}{{.Path}}{{end}}{{end}}", "./"+pkg)
	if err != nil {
		return "", errors.New(firstLine(out, err))
	}
	return parseBuiltSDK(out)
}

// parseBuiltSDK reads "module<TAB>version<TAB>replacement" lines, one per linked
// package. It returns the SDK module's version, "none" if the SDK is not linked,
// and an error for any replacement (a fork or a local path) or when the SDK
// appears with two versions.
func parseBuiltSDK(out []byte) (string, error) {
	version := "none"
	for _, l := range strings.Split(string(out), "\n") {
		f := strings.Split(strings.TrimRight(l, "\r"), "\t")
		if len(f) < 3 || !strings.EqualFold(f[0], sdkModule) {
			continue
		}
		if f[2] != "" {
			return "", fmt.Errorf("%s is replaced by %s; a replaced SDK is not the suite the waiver lists are cited against", sdkModule, f[2])
		}
		if version != "none" && version != f[1] {
			return "", fmt.Errorf("%s is linked at two versions, %s and %s", sdkModule, version, f[1])
		}
		version = f[1]
	}
	return version, nil
}

func goDirective(goMod []byte) string {
	m := regexp.MustCompile(`(?m)^go\s+([0-9][0-9A-Za-z.]*)`).FindSubmatch(goMod)
	if m == nil {
		return ""
	}
	return string(m[1])
}

func fileSHA256(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type limited struct {
	buf bytes.Buffer
	max int
}

func (l *limited) Write(p []byte) (int, error) {
	if room := l.max - l.buf.Len(); room > 0 {
		if len(p) > room {
			l.buf.Write(p[:room])
		} else {
			l.buf.Write(p)
		}
	}
	return len(p), nil
}

// runCmd runs a trusted tool with a fixed environment and returns capped combined output.
func runCmd(ctx context.Context, dir string, env []string, max int, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = env
	l := &limited{max: max}
	cmd.Stdout, cmd.Stderr = l, l
	killGroup(cmd)
	err := cmd.Run()
	return l.buf.Bytes(), err
}

func firstLine(out []byte, err error) string {
	s := strings.TrimSpace(string(out))
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		// prefer the last line for build tools: it is usually the error
		lines := strings.Split(s, "\n")
		s = strings.TrimSpace(lines[len(lines)-1])
		if s == "" {
			s = strings.TrimSpace(lines[0])
		}
	}
	if s == "" && err != nil {
		s = err.Error()
	}
	return Sanitize(s)
}
