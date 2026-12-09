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
`pass-waived (N)`, never `pass` (see "Waivers"). `unlisted` is a decision in the manifest (`unlisted: <reason>`): the connector is not evaluated, nothing runs for it,
and the page shows the reason. Everything else is a non-pass: `fail`, `timeout`, `build-failed` (clone not at the pinned SHA, compile error, compose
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
  delivery: at-most-once                             # optional; only value besides the default. See "At-most-once connectors"
  delivery_alternative: https://github.com/ConduitIO/conduit-connector-jetstream   # required with delivery
  sides: source                                      # optional: source | destination, a declared one-sided connector
  destination_verification: none                     # optional: the destination test cannot observe delivery
  destination_verification_reason: why, with a pointer to the code   # required with destination_verification
  compose_services: [pulsar]                         # optional, at most 8: start only these compose services
  env:                                               # optional, at most 8: extra environment for the test binary
    VITESS_ADDRESS: localhost:33575
```

`apt` names Debian packages the connector's cgo build needs on the runner. Only names in `AllowedApt`
(`internal/labsaccept/manifest.go`) are accepted, and the generated workflow installs exactly that list in a step before
any connector code runs. Adding a name is a reviewed change to that file.

`compose_services` is what a connector's own Makefile does when its compose file holds services that cannot run
together (pulsar and pulsar-tls both bind host port 8080): `docker compose up` gets those names and nothing else.

`env` carries the address of the compose service, the value the connector's own CI hands its test; a connector that
skips when the variable is unset would otherwise be `skipped` for a reason that is the runner's, not the
connector's. The manifest is public and the matrix holds no secrets, so a value is never a credential for anything but
the throwaway container. Keys must match `^[A-Z][A-Z0-9_]{0,63}$` and may not be `PATH`, `HOME`, `TMPDIR`, `LANG`,
or start with `GO`, `LD_`, `DYLD_`, `GITHUB_`, `ACTIONS_`, `RUNNER_`, `DOCKER_`, `CGO_`, `GIT_`, `SSH_`; values are
1 to 256 printable ASCII characters. The runner adds nothing else to the test binary's environment.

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
denied test of that SDK version on the waived test's side, each ending in `pass`. The side is the name prefix:
`TestSource_*` needs the source denied tests, `TestDestination_*` the destination one, and the `TestSpecifier_*`
tests need all of them. A source-only or destination-only connector has the other side skipped by the SDK
(`skipIfNoSource`, `skipIfNoDestination`: v0.12.0 `acceptance_testing.go:884` and `:890`, v0.14.1 `:887` and `:893`),
so requiring those would make every waiver for it inert. The skips themselves are counted by "One-sided connectors" below. A connector-defined wrapper that borrows a waivable name
(`TestAcceptance/cdc/TestSource_Configure_Success` skipped before the SDK suite runs) therefore does not apply.

## One-sided connectors

A source-only or destination-only connector has every test of the other side skipped by the SDK. Those skips are
counted as side-absent, not uncovered, only when all of these hold; otherwise they stay uncovered skips and the run is
`skipped`:

- the manifest declares the connector one-sided (`sides: source` or `sides: destination`); a connector cannot declare
  it by skipping, so a two-sided connector that `t.Skip`s with the SDK's text gets nothing;
- under each matching top-level test, every test of the absent side is skipped (a partial skip, or one that ran, fails
  the whole set);
- each skip's output is exactly the SDK's message at the cited line of `skipIfNoSource` or `skipIfNoDestination`:
  `connector is missing the field NewSource` or `NewDestination`, printed as `acceptance_testing.go:<line>: <message>`
  (v0.12.0 `:886` and `:892` inside the functions at `:884` and `:890`; v0.14.1 `:889` and `:895` inside `:887` and
  `:893`).

Side-absent skips are listed in `result.json` `side_absent`, not in `skips`, so a one-sided connector can be `pass` or
`pass-waived`. `aggregate` re-checks the claim against the manifest and the test list (exactly every absent-side test
under every acceptance test, each a skip); it cannot re-read the message, because a result carries no test output, so
that one check rests on the runner, like the rest of a result.

## At-most-once connectors

Some systems are at-most-once by protocol. Core NATS pub/sub is one: a message is delivered only to the subscribers
connected when it is published, and nothing is stored. `conduit-connector-nats-pubsub` cannot resume from a position
and cannot replay, so the SDK acceptance tests that need either are skipped, and all three are on the never-waivable
list. A plain run would call it `skipped` forever, which says nothing about what it does pass. A manifest entry may
therefore declare `delivery: at-most-once` (with `delivery_alternative`, the connector to use for at-least-once).

**Label**, from the delivery-semantics section of conduit-connector-nats-pubsub (#183). Source: "messages published while
the pipeline is stopped, restarting or disconnected are lost; messages a slow consumer drops are lost; messages received
but not yet read are discarded at stop; records not yet durably written downstream are lost at a crash." Destination:
"records are lost when no subscriber is connected, when a slow subscriber is dropped by the server, when a cluster route,
gateway or leafnode link fails, and when the server restarts before delivery, after Conduit acked them; any failed Write
can duplicate records." An entry with `sides: source` carries only the source label and `sides: destination` only the
destination label. The aggregate
(`matrix.json` `delivery_note`, and the job summary) carries it with a pointer to the alternative, for nats-pubsub
[conduit-connector-jetstream](https://github.com/ConduitIO/conduit-connector-jetstream) (at-least-once).

**Rule.** An entry with `delivery: at-most-once` gets the outcome `at-most-once` (never `pass`, never `pass-waived`)
when its only non-passes are skips of the tests below, exit status is 0, and every other denied test of the SDK
version passed beside them in the same suite instance. Anything else is judged as before: a failure, a crash, a
different skip, an SDK version with no cited list, a connector-defined wrapper node. The field never turns a failure
into anything, and without it the same skips stay `skipped`. `aggregate` re-derives the outcome from the result's
test list, so a result cannot claim the category for an entry that does not declare it, and a `pass` reported for a
declared at-most-once entry is shown as `at-most-once`. Waivers do not combine with the inherent skips: a waiver needs a
whole suite instance, which a run that skips them is not. `at-most-once` is not listable; the blockers and
`publishable: false` are unchanged.

Inherent to at-most-once, each cited in `denylist.go` (`DenyEntry.AtMostOnce`) at both cited SDK versions:

| Denied test | Why a skip is inherent |
| --- | --- |
| `TestSource_Open_ResumeAtPositionSnapshot` | Writes records before any subscription exists, acks half, reopens at the last position and requires the rest. Needs replay from a position. |
| `TestSource_Open_ResumeAtPositionCDC` | The same, with CDC records. |
| `TestSource_Read_Success` | Its `snapshot` subtest writes 10 records before the source exists, opens "listen from beginning" and requires all 10. Needs replay. See below. |

Not inherent, so they must pass: `TestSource_Read_Timeout` (teardown of an opened source) and
`TestDestination_Write_Success`. Caveat on the second: the nats-pubsub driver's `ReadFromDestination` returns the
records it was given, so that test does not observe delivery. The manifest says so with `destination_verification: none`
and a reason; the result reason, `delivery_note` and job summary then say "destination not verified", the test is
never counted as evidence, and an entry that would otherwise be `pass` or `pass-waived` becomes `skipped`. The destination can lose messages too (core publish
gets no server ack); conduit-connector-nats-pubsub#183 makes it refuse to open without `allowMessageLoss: true` for that reason.

**`TestSource_Read_Success` at the pin.** nats-pubsub (`bc90cf70`, SDK v0.12.0) skips it with the comment "doesn't
persist messages". That is a harness limitation, not a hidden read bug: with the skip removed at that commit
(2026-12-04, nats 2.10.20, `go test -run TestAcceptance`) `Read_Success/snapshot` fails with `context deadline
exceeded` (the 10 records were published before the source subscribed, so they are gone) and `Read_Success/cdc`
passes (20 records written while the source runs, unique positions, records equal), as does `Read_Timeout`. The
matrix run keeps the skip, so the live-read path is not in matrix evidence; it is covered by the connector's own
integration tests and by this one-off run.

## Not done yet

The 61-repository manifest (the pilot manifest has two entries), the integrity gate and `integrity-gaps.yaml`, suite v2 report verification,
the pull-and-publish job in `ConduitIO/conduit`, registry `conformance` blocks, de-listing automation. See the design's
effort table (PRs 2 to 5).
