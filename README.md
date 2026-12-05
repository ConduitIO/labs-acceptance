# labs-acceptance

Acceptance matrix for conduitio-labs connectors. For each connector in `manifest.yaml` it checks out a **pinned
commit**, builds the connector's acceptance test binary, runs it twice against the real system, and writes a
machine-readable evidence record. Design: `docs/design-documents/20261203-labs-acceptance-matrix.md` in
[ConduitIO/conduit](https://github.com/ConduitIO/conduit).

This repository runs third-party code, so it is deliberately empty of anything worth stealing: no secrets, no deploy
keys, no environments, no packages, no caches, `contents: read` only. `internal/labsaccept/workflowlint_test.go`
fails CI if a workflow breaks any of that. `actions/cache` stays banned for one reason: a cache entry written by one run
is restored by later runs, so it is the only channel by which code in one run could influence another. Artifacts are
per run and nothing else persists between runs.

## What "pass" means

`pass` is assigned only when all of these hold (`Classify` in `internal/labsaccept/classify.go`):

1. The test binary exited 0 **and** the `test2json` event stream agrees. Either alone is not enough.
2. At least one top-level test matched the entry's `run` pattern, it passed, and at least one acceptance case passed
   beneath it. Zero events is `no-test`, never a pass.
3. No test beneath it was skipped. A skip is `skipped`.
4. Two consecutive runs on the pinned commit agree. Pass then not-pass is `flaky`.
5. The manifest says `system: real` and the test package imports no known in-memory fake (`miniredis`, `sqlmock`).
   Otherwise `fake`.

A connector whose only non-pass results are skips or failures covered by active, reviewed **waivers** is
`pass-waived (N)`, never `pass` (see "Waivers"). Everything else is a non-pass: `fail`, `timeout`, `build-failed` (clone not at the pinned SHA, compile error, compose
failure), `needs-secrets`, `pending`, `infra-failed` (Docker unavailable, or a job produced no result). **Pending is
pending, not passing**: suite `v2` and `service-container` entries are recorded `pending` until the runner supports
them. **Only `pass` can ever be listed, and nothing is listable yet**: the integrity gate (an open data-integrity gap
overrides a pass) is not built and the run-to-entry binding is not verified by a consumer, so every aggregate row
carries `listable: false` and says why.

A v1 pass says the connector can be written to and read from through the SDK interfaces one call at a time. It says
nothing about acks, crashes or ordering.

## Trust model

`pass` is self-reported by code the project does not control: `go test -json` parses the test binary's stdout, and test
code can print `--- PASS`. The runner compiles the binary itself (`go test -c -trimpath`), hashes it, runs it directly
and requires exit status 0, so a naive spoof that exits non-zero is a `fail` (tested by the `spoof` fixture). A
determined hostile repository can still print a clean stream and exit 0; the result is display metadata, not a trust
input.

- The runner environment for the test binary is an allowlist (`PATH`, a fresh `HOME`, `TMPDIR`); no token is inherited
  by it. That is not isolation from the runner's other processes; see below.
- Dependencies are never bumped (`-mod=readonly`); the SHA the checkout lands on must equal the pin.
- Results are untrusted: `aggregate` decodes each strictly, validates every field and cap, requires `run_url` to be a
  run of this repository, and (in a per-entry run, `--entry`) accepts a result only for that run's own entry, from that
  entry's artifact directory and that run's `run_url`. This is a second line of defence, not the isolation: see
  "What is isolated, and what is not" below.
- Nothing in this repository pushes, comments or writes. Publishing is a pull by another repository.

## Evidence format

`result.json`, one per connector, schema in `schema/result.schema.json` (kept in step with the Go type by a test).
It records the connector repo and commit SHA, the SDK version (from the pinned `go.mod`), the acceptance suite
(`level` plus revision; for v1 the suite ships in the SDK, so the revision is `sdk@<version>`), the run date, the CI
run URL, the result per test, per-run exit codes and counts, the test binary sha256, and the image digests of any
compose services. `aggregate` joins them into `matrix.json` plus a Markdown job summary.

## Manifest

```yaml
- repo: conduitio-labs/conduit-connector-rabbitmq
  commit: 5e22de7d885ddb3213c065e85e3eb9338ce8c6c4   # 40-hex; a branch or tag is a lint error
  suite: v1                                          # v1 | v2
  system: real                                       # real | fake
  services: compose                                  # compose | service-container | none | secrets
  compose_file: test/docker-compose.yml              # required for compose
  package: .                                         # optional, default "."
  run: ^TestAcceptance                               # optional, default "^TestAcceptance"
  timeout: 15m                                       # optional, default 15m, max 60m
```

A repository enters the matrix, or its commit changes, only by a PR editing this file.

## Run locally

```sh
go run ./cmd/labsaccept lint --manifest manifest.yaml
go run ./cmd/labsaccept run --repo conduitio-labs/conduit-connector-rabbitmq --out result.json \
  --compose-project labsacc-local-rabbitmq --rmi
go test ./...        # fixture connectors in internal/labsaccept/testdata
```

A local result has an empty `run_url` and is rejected by `aggregate`: only CI runs are evidence.

## Workflows

- `ci.yml`: unit tests, fixture connectors, manifest lint, waiver lint, workflow lint, and `sweep-canary` (exercises
  the sweep hygiene step below on a real runner). Runs on every PR.
- `entry-<name>.yml`, one per runnable manifest entry, **generated** by `go run ./cmd/labsaccept workflows` (a test
  fails if a file drifts or an entry has none). Each is its own workflow, hence its own workflow run: `run` (clone,
  build, run the suite twice, sweep, upload `result-<name>`) then `aggregate`. Triggers: nightly, `workflow_dispatch`
  (no inputs) and same-repository PRs touching the manifest or runner; a fork's PR never reaches `run`.

### What is isolated, and what is not

The connector's test code is untrusted. These are the facts the design rests on, stated exactly:

- **Separate runs.** A run's `ACTIONS_RUNTIME_TOKEN` can write every artifact of that run and of no other run. Each
  connector therefore has a run of its own, with its entry as a literal in the file (no matrix, no dispatch input), so
  connector A cannot create, replace or delete connector B's result artifact. What remains is a connector forging its
  own row, which the design accepts (1b.4): `pass` is self-reported by code we do not control.
- **`env -i` only stops inheritance.** It keeps the test binary from receiving `ACTIONS_*` in its environment. It does
  not stop a process the test leaves behind (a `setsid` child, a `docker run -d` container, anything started through
  the `runner` user's passwordless `sudo` or `docker` group) from reading a later step's token out of
  `/proc/<pid>/environ`.
- **Sweep before any token (hygiene, not a security control).** `labsaccept sandbox snapshot` records processes and
  containers before the test; `sandbox sweep` runs after it, before `upload-artifact`, kills every process and
  removes every container not in the snapshot, and fails the job if any remain. `upload-artifact` runs only if the
  sweep succeeded. It narrows what a stray process can read. It does not contain a connector that is trying to get
  around it, and nothing here claims it does. `ci.yml` exercises it on a real runner with a `setsid` child, a root
  process and a detached container, which checks that the step works, not that a hostile connector is contained.
- **Second line of defence.** `aggregate --entry` refuses a result whose repo is not the run's entry, that is not in
  that entry's artifact directory, or whose `run_url` is not this run's.
- **Not isolated.** What limits the damage is the per-run token scope and the absence of secrets; the sweep only
  tidies up. The runner VM is shared by the steps of one run, so a hostile connector can still forge its own row, read anything on its own runner and make outbound
  network calls. There are no secrets here to read. A process that outlives the sweep by exploiting the sweep itself
  is not considered.
- **Not yet built.** Nothing verifies, on the consuming side, that a result came from the run dedicated to that
  entry (design PR 3: the `conduit` pull job binds each run id to its entry). Until it does, every row carries the
  blocker `run-to-entry binding is not verified by a consumer yet...` and `matrix.json` has `"publishable": false`.
  Any consumer must refuse a matrix that is not publishable; a test fails if any code sets `Listable` or
  `Publishable` to true.

## Waivers

`waivers.yaml` lists reviewed excuses for individual skipped or failing acceptance tests. It exists so that a
connector with a documented, tracked gap can show what it does pass without hiding the gap. It does not change
publishability: `publishable` stays `false` and the blockers stay.

```yaml
- connector: conduitio-labs/conduit-connector-example   # a manifest repo
  sha: 0123456789abcdef0123456789abcdef01234567         # 40-hex, must equal the manifest pin
  test: TestAcceptance/TestSource_Configure_Success     # exact name as reported; last segment must be a waivable SDK test
  reason: Why the test is skipped or fails.
  issue: https://github.com/conduitio-labs/conduit-connector-example/issues/1
  expires: 2027-02-01                                    # at most 90 days after the entry's commit date
```

- **Schema.** Unknown fields are rejected. `labsaccept lint-waivers` checks every field, that the connector and SHA
  match `manifest.yaml`, and the 90-day cap. The cap is measured from the commit date of the entry (`git blame`
  over its lines), so editing an entry restarts the clock and goes through review again. CI needs full history for this.
- **Fail closed.** A waiver applies only when connector, SHA and test all match exactly, it has not expired, and the
  test is one of the cited waivable tests of the connector's SDK version (see "Which tests can be waived"). An expired waiver, a SHA mismatch, or a waiver for a test that did not run leaves the
  test counting as it did before. Waivers that do not apply are reported in the job summary and as annotations; they
  do not fail CI.
- **Result.** `pass-waived (N)` is a different outcome from `pass`. `result.json` and `matrix.json` list each waived
  test with its reason and issue. `aggregate` re-derives the claim from the result's test list and the waivers on
  the branch, so a result cannot assert its own waivers. A waiver explains exit status 1 only; a panic or timeout is
  never waived.
- **Review.** `CODEOWNERS` makes `waivers.yaml`, `manifest.yaml` and `.github/` need the owner's review.

### Which tests can be waived

`internal/labsaccept/denylist.go` holds `SDKSuites`, keyed by the `conduit-connector-sdk` version in the
connector's `go.mod` at its pinned SHA. Each entry is read from `acceptance_testing.go` at a tag, cites the commit,
and gives file and line for every test: 8 waivable ones (specification, parameters, Configure) and 5 that guard data
integrity and can never be waived (acknowledgement, positions and resume, unique positions, no loss, teardown of an
opened connector). The dispatcher `Test` is neither; it runs the others. Cited today: `v0.12.0`
(`ac960937b97a7b0015ab3d1b7fe5c3c1518aec80`) and `v0.14.1` (`8acb9a87bf645dfba79518b9172a12cfc063dea5`).

It is an allowlist. The final `/` segment of a waiver's test must equal, exactly and case-sensitively, one of the
waivable names. A wrapper node such as `TestAcceptance/cdc`, a prefix, a case variant, a regexp metacharacter or a
subtest of an SDK test is refused. A connector whose SDK version has no cited entry has every waiver refused, with
that reason in the result; supporting a new SDK version means reading its suite and adding a cited entry.

The version is taken from the build, not from go.mod text. Builds run with `GOWORK=off`; after the test binary is
built, `go list -deps -test` names the module of every linked package (`go version -m` has no dependency lines for
test binaries). A replacement of the SDK module, a fork or a local path, is a build-fail, and so is a go.mod version
that differs from the built one. The linter pre-checks go.mod at the pinned SHA, but the classifier decides on the
built version, and `aggregate` on the version in the result.

A waiver also needs a real suite instance: the waived node's parent must have, as direct children in the run, every
denied test of that SDK version, each ending in `pass`. A connector-defined wrapper that borrows a waivable name
(`TestAcceptance/cdc/TestSource_Configure_Success` skipped before the SDK suite runs) therefore does not apply.

## Not done yet

The 61-repository manifest (the pilot manifest has two entries), the integrity gate and `integrity-gaps.yaml`, suite v2 report verification,
the pull-and-publish job in `ConduitIO/conduit`, registry `conformance` blocks, de-listing automation. See the design's
effort table (PRs 2 to 5).
