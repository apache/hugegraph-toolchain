# Hubble verification

Choose checks by the behavior a change can affect. This guide reuses the existing
runners and adds one controlled-browser command; it does not replace the live
distribution gate or require a PD/HStore/Vermeer cluster for every PR.

## Three validation layers

| Layer | Run it for | What a pass establishes |
| --- | --- | --- |
| Quick / unit | Logic, API contracts, translations, types and focused regressions | The named assertions pass in their test environment. DOM mocks do not establish browser layout or real service behavior. |
| Controlled browser | UI, navigation, rendering and user-visible error recovery | The current production frontend completes the named Chrome flows against controlled API responses. It does not establish real authentication, PD discovery, Store counts or Vermeer execution. |
| Live | Service contracts, connection discovery, authentication, packaging and deployment acceptance | Only the requested checks against the identified real services, data and account. Preserve the runner's remaining coverage and missing-input status. |

PR CI retains the existing build/unit checks and real single-graph smoke. The
candidate lane additionally runs the controlled-browser gate once. Broader live
PD/HStore/Vermeer acceptance remains an explicit pre-release or manual run; the
single-graph smoke does not prove that matrix.

## Select the checks

| Change | Minimum checks before claiming it verified |
| --- | --- |
| Documentation only | Check links, commands and factual claims. Run a script's focused tests if its documented interface changes. |
| Frontend logic, types or translations | Relevant Jest tests, ESLint, TypeScript and i18n checks. Widen to the frontend suite for shared behavior. |
| UI, CSS, routes or a visible error state | The frontend checks above, `pnpm verify:ui`, and Chrome interaction with the changed flow. Check login/anonymous visibility, graph/GraphSpace switching, the next action, empty/error states and recovery where affected. Inspect screenshots; their existence alone is not visual approval. |
| Backend/API, permissions or connection resolution | Relevant Java and contract regressions. Add controlled-browser coverage when the response changes UI behavior. Use live verification for claims about real authorization, discovery or service execution. |
| Shared graph rendering, IDs or result size | Relevant visualization/runtime tests, the existing PNG contract, and browser checks for the changed interaction and representative data shape. Report scale/performance separately from small-fixture correctness. |
| SDK, launchers or distribution | Existing SDK provenance checks, packaging/launcher tests and the packaged live gate. Do not substitute a frontend fixture for distribution acceptance. |

The table is a minimum selection rule, not a requirement to run every matrix for
every edit. Reuse a passing check until a new change, failure or unresolved concern
justifies rerunning it. Keep heavy builds bounded on shared machines.

## Commands and evidence

For packaged API verification, the [single-graph smoke runner](../hubble-dist/assembly/travis/verify-hubble-issue-694.sh)
replaces the old Behave script.

Use the repository's pinned Node/pnpm and install Playwright Chromium. From
`hugegraph-hubble/hubble-fe`, run `pnpm install --frozen-lockfile` once and
`pnpm exec playwright install chromium` if the browser is not installed:

```bash
pnpm lint && pnpm typecheck && pnpm i18n:check
pnpm test:ci
pnpm verify:ui
```

For a narrow local change, run the relevant Jest paths instead of the full suite;
CI still runs its configured suite. The UI command calls the existing frontend
build helper: it reuses a verified production build or performs the frozen install
and rebuild when needed. It then starts a local preview, invokes the existing
deployment regression runner, checks its report, and stops the preview.
It writes `browser-report.json`, `verification.json` and screenshots under
`hugegraph-hubble/target/hubble-ui-fixture` by default. A missing, failed or invalid
report cannot satisfy the gate. The report's named checks define its coverage;
add an affected-flow regression when the existing checks do not cover a bug.

The fixture gate checks core login/anonymous access, GraphSpace editing and
switching, graph-scoped query results, delayed tasks and actionable failures.
It also checks selected query controls and the empty state at desktop and tablet
widths for clipping, pointer-hit obstruction, real clickability and horizontal overflow.
Zero opacity on a control or its ancestors is rejected. Hit-testing does not
detect purely visual overlays with `pointer-events: none`; inspect screenshots
for those and other painted occlusion.
These are functional usability checks, not pixel-golden comparisons or a full
site-wide visual audit. Inspect the saved screenshots for other visual defects.

From the repository root, use JDK 17 and Python 3.9 or newer. The backend needs
the HugeGraph Server SDK version selected by the root POM (`1.8.0` by default).
For the default `release` mode, make the matching SDK POMs and JARs available
through your Maven settings (for example, from an ASF staging repository) or in
your local Maven repository before running offline.

If those artifacts are unavailable or you are validating the locked candidate,
follow [Build the locked candidate](../../docs/java17-migration.md#build-the-locked-candidate)
through the `install-candidate-sdk.sh` command. Then use the install and test
commands below. Add `-Dmaven.repo.local="$candidate_dir/m2"`,
`-Dhugegraph.version=1.8.0` and `-Dsdk.validation.mode=candidate` to both commands.

Install the Client and Loader from the same checkout as Hubble before running
its backend unit tests:

```bash
mvn install -pl hugegraph-client,hugegraph-loader -am \
  -Dloader.distribution.skip=true -Dmaven.javadoc.skip=true -DskipTests -ntp
mvn test -P unit-test -pl hugegraph-hubble/hubble-be -ntp
```

In `release` mode, use the same Maven local repository for both commands. For
parallel checkouts, add `-Dmaven.repo.local=/path/to/isolated-m2` to both
commands with a different path for each checkout.

In `candidate` mode, bootstrap a separate `candidate_dir` for each checkout
and use its `-Dmaven.repo.local="$candidate_dir/m2"` for both commands.

Use the unit-test profile for the full backend unit suite. The Maven selectors
`-Dtest=UnitTestSuite` and `-Dtest=org.apache.hugegraph.unit.UnitTestSuite`
use the same discovery. Direct JUnit launches and compound Maven selectors
that match the legacy suite still use its handwritten list. To run a single
test class, pass its name with `-Dtest`.

For an already running real deployment, configure its credentials through the
environment and provide an existing data/permission fixture. From
`hugegraph-hubble`:

```bash
node hubble-dist/assembly/travis/run_ui_full_acceptance.js --hubble-url "$HUBBLE_URL" --graph-fixture "$HUBBLE_GRAPH_FIXTURE"
```

The [browser regression guide](browser-regression-guide.md) and
[README distribution instructions](../README.md#browser-acceptance) describe the
fixture contract and packaged gate. Preserve `requestedSmokeStatus`,
`overallAcceptanceStatus`, requested checks and remaining coverage. A passing
requested smoke can still report overall acceptance as incomplete. Required
missing inputs produce `needs input` (exit 2); failures exit 1. Neither is a pass.

Keep routine reports and screened screenshots in CI artifacts or PR attachments.
Packaged live smoke uploads sanitized reports and browser evidence. Process logs
stay in the private runtime directory. For local startup debugging, run
`run_live_hubble_smoke.py` with `--foreground-start --keep-work-dir` and a
private `--work-dir`. Failed runs retain the launcher log there, as do
successful runs with `--leave-running` while the foreground process is still
using it. Stop the process before removing its log.
If a daemon launch has no recorded PID, cleanup remains unverified and retains
the private runtime directory for inspection.
The packaged CI wrapper uses generated fixture identifiers. Successful reports
from direct runs with a custom prefix or connection name retain those values
for local handoff and should stay private.
Commit only selected core images with lasting documentation value and a scope
caption. Record the tested revision, any relevant uncommitted changes, command,
environment and evidence location. Evidence from an older build does not verify
the current change. Never include credentials in reports or command arguments.

## AI iteration checklist

1. Fetch and identify the base; inspect existing issues and PRs to avoid duplicate
   fixes. Read the relevant contributor and compatibility rules.
2. State the intended behavior and its acceptance checks. Resolve factual
   questions by inspection; ask the user to choose unresolved requirements or
   design alternatives before dependent implementation.
3. Reproduce a defect and choose the smallest relevant regression. Where
   practical, show that it fails against the old behavior and passes with the fix.
   Record why a negative control or live reproduction is unavailable.
4. Make the bounded change, then run the selected checks. For UI work, verify the
   actual action and recovery path in Chrome, beyond the presence of an element.
   Preserve a reusable scenario in the existing runner when it prevents recurrence.
5. Investigate failed assertions, unexpected API requests and browser errors.
   Change fixtures, assertions or timeouts only for an explained behavioral or
   measured runtime reason, not merely to turn a check green.
6. Report what passed, failed, needs input or remains untested, with evidence and
   the tested revision. Separate quick/unit, controlled-browser and live results;
   do not infer deployment usability or full acceptance from test counts.
