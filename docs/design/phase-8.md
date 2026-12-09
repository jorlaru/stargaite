# Phase 8 design: a light console, a signed release, presets checked live

Status: accepted by the owner on 2026-12-08, not built. It builds on the code at `61cdcb2` and on `docs/design/phase-7.md` (cited as
"phase-7 §N"). Code is cited as `path:line` of `61cdcb2`.

## 1. Why

The proxy is minimal; the console is not. It is 10,627 lines of production code (66 % of the proxy's 16,084) and
22,600 lines of tests, and every new proxy feature (a cache, key pools, a new endpoint) would ask for new screens. The
owner stopped the earlier phase 8 draft (a guided console redesigned everywhere) on 2026-11-26: "creo que estamos
perdiendo el concepto minimalista con la consola", and on 2026-11-27 chose the light shape: **only the first run is
guided; afterwards the console reports and gets out of the way**, as `git status` does.

The findings of the owner's clean install of phase 7 still stand, and the guided flows that remain must fix them:

| Finding | What happened | Root cause |
|---|---|---|
| G1 | Everything the same grey on black | No style anywhere (`internal/console/ui/guided/front.go:80` allows ANSI, nothing emits it) |
| G2 | The selector is hard to find | The cursor row is marked by `"> "` only (`internal/console/piece/pick.go:94`, `confirm.go:41`, `paid.go:58`) |
| G3 | You don't know where you are | The frame shows step titles only (`guided/model.go:184`); nothing names the task |
| G4 | What you answered disappears | A question is erased once answered (`guided/model.go:143`) |
| G5 | The status line repeats, `Left …` after leaving | The home says its summary each time it is shown (`task/home.go:47`, built at `:119`) |
| G6 | Logs are mixed with the questions | Every said line is printed above the frame in the questions' style |
| G7 | A typo in the effort (`meidum`) reached the proxy | The effort is free text (`task/makealias.go:61`) |
| G8 | Esc throws away the whole task | Esc is `ErrLeave` on every piece (`piece/piece.go:37`) |
| G9 | Two error lines run together | `proxy.go:410` joins with `"\n"`, printed through `ui.OneLine` |

The same phase makes the project usable by someone who does not build it (there is no release, tag or published
image) and checks the presets against their live providers (8 of 18 are marked `untested`; no CI calls a provider).

## 2. Goals, non-goals, anti-goals

Goals:

1. **The console does only what the admin CLI cannot**: the machine (install, upgrade, back up and restore, publish
   with TLS, stop and start, logs, uninstall), the secrets in `.env`, and the guided flows that need a provider's
   model list, a free key check or a key shown once (provider, alias, key, and the first run that chains them).
   Everything else is the admin CLI, reached in one short command.
2. **`./setup.sh` after the first run reports and exits**: what exists, what needs attention, and the exact command
   for each next step (§4). No menu, no loop.
3. **The guided flows read clearly** (G1–G4, G6–G9): where you are, what you answered, which row is selected, which
   keys do what, Esc back one question.
4. **A signed release** anyone can install without Go (§7).
5. **Presets checked live** by a manual workflow with a cap on calls fixed by construction (§8).
6. **A lower ceiling** for the console's code (§10), and the rule that **no new proxy feature adds console
   screens**: it is used through the CLI, `apply` or the docs.

Non-goals: a full-screen app (the owner's direction B, deferred for speed), a menu of any kind, new proxy features,
any change to the proxy's code (`internal/` outside `internal/console`, `cmd/stargaite`), the provider prompt cache
(phase 9), translating the console. The console, `setup.sh`, `tests/setup`, `tests/contract`, the `Makefile`, the
`Dockerfile`, `.github/workflows` and the docs may change.

Anti-goals, which make this a failure even if it works:

- A capability that only the console offered today disappears without a documented command or recipe (§3 is the
  contract).
- Slower: `./setup.sh` to its status, or a key press to its frame, measured worse than `61cdcb2` (§9).
- A paid call nobody announced, a workflow that runs on its own, or a live check whose calls are not bounded.
- Going back that repeats a change: a write, a paid call or a recreate run twice because the reader pressed Esc.
- A screen that only reads in colour: with `NO_COLOR` the selection, the header and the ✓ must stay clear.
- Breaking plain mode (phase-7 §4.4): every subcommand still runs from flags without a terminal, exit 2 naming the
  missing flag.

The owner's phase-7 rule "the console always guides" (phase-7 §2, `phase-7.md:30`) is replaced by: **the guided
flows guide; afterwards the console tells you the command.**

## 3. What stays and what goes

The CLI below is the admin CLI as `./setup.sh cli` runs it (§3.1). Its commands are `settings`, `providers`,
`targets`, `models` (aliases), `keys`, `usage`, `telemetry`, `validate`, `apply`, `export` (`internal/cli/cli.go:223-337`).

| Today | Phase 8 | Afterwards |
|---|---|---|
| Home menu (`task/home.go`) | Goes | `./setup.sh` prints the status (§4) |
| First run (`install`) | Stays, guided, look of §5 | `./setup.sh` when the rule of §4 says it is not set up, or `./setup.sh install` |
| Add providers (`provider`) | Stays: the first run uses it; free key check; writes `.env`; recreates | `./setup.sh provider`; a new key for an existing provider: `--provider <name> --replace` |
| Make an alias (`alias`) | Stays: the only place that lists a provider's models; paid check announced | `./setup.sh alias`; on an existing alias it adds fallbacks (§3.2) |
| Give a key (`key`) | Stays: key shown once, then a first answer | `./setup.sh key` |
| Open to the network, Upgrade, Back up, Restore, See logs, Stop/start/restart, Uninstall | Stay as subcommands; at a terminal they ask only their own questions and confirmations | as today |
| See what exists (`status`) | Becomes the default view (§4) | `./setup.sh` or `./setup.sh status [--check]` |
| Change a provider: its key, timeout, plan, remove (`task/changeprovider.go:59-63`) | Goes | key: `./setup.sh provider --provider <p> --replace`; timeout, plan: `cli providers set <p> --total-ms … --billing … --quota …`; remove: §3.2 |
| Change an alias: fallbacks, order, effort, cap, see what it sends, remove | Goes | add a fallback: `./setup.sh alias --alias <a>` (§3.2); order or drop: `cli models set <a> --target <first> --target <second>` (the whole list); effort, cap: `cli models set <a> --effort … --max-output-tokens …`; what it sends: `cli models explain <a>`; remove: `cli models remove <a> --yes` |
| Change a key: rotate, revoke, aliases, limits, budget | Goes | `cli keys rotate <k>` (prints the new secret once), `cli keys revoke <k>`, `cli keys set <k> --model … --rpm-limit … --budget …` |
| See usage and cost | Goes | `cli usage show …` |
| Check everything | Goes | `./setup.sh` lists every warning (§4); `cli targets verify <t> --max-output-tokens 64` checks one; `cli validate` all |
| Removing an orphan target from See what exists (`whatexists.go:115-118`) | Goes | the status lists it with `cli targets remove <t> --yes` |
| Cap spending (`budget`) | Goes (owner, §11) | `cli settings set --budget limit_usd=…,reset_interval=…` (instance), `cli models set <a> --budget …`, `cli keys set <k> --budget …`; prices first: `cli targets set <t> --pricing …` (which clears the target's check: then `cli targets verify <t>`) |
| Send traces (`telemetry`) | Goes (owner, §11) | `./setup.sh secret LANGFUSE_PUBLIC_KEY LANGFUSE_SECRET_KEY` (one recreate), then `cli telemetry unset --yes` and `cli telemetry set --preset langfuse --otlp-endpoint …`, then `cli telemetry test` |

### 3.1 Two new subcommands

- **`./setup.sh cli <args…>`** runs the admin CLI inside the container, with the arguments unchanged. It goes
  through the console binary, which already knows how to reach the admin plane after `./setup.sh remote` (the
  `STARGAITE_ADMIN_URL` and `SSL_CERT_FILE` it passes from the override, `host/exec.go:51-58,400-411`); it adds a
  terminal to the exec when standard input and output are one. Its exit code is the CLI's. `cli --help` lists the
  CLI's commands. It ends the `docker compose exec stargaite stargaite …` mistake (the entrypoint is `/stargaite`).
- **`./setup.sh secret <VAR>… [--unset]`** writes (or with `--unset` removes) variables in `.env` (0600) and then
  recreates the container once, so the proxy reads them. Each value is typed hidden at a terminal, or, without one,
  read from standard input one line per variable; never from an argument, never printed. It reuses `host.EnvSet`
  (`host/files.go:50,107`) and the recreate step (`task/steps.go:86`). A name that is not a variable name or that
  the console owns (`STARGAITE_*`) is refused.

### 3.2 Two small capabilities moved into what stays

- **Add a fallback to an existing alias**: `./setup.sh alias --alias <existing>` today extends it only with
  `--fallback` (`makealias.go:116-131`); at a terminal it now offers the same model list and paid check to pick the
  new fallback. The code is the one Change an alias uses today (`changealias.go:111-173`, which moves next to
  `makealias.go`).
- **Remove a provider and its key**: the recipe is `cli models set …` to drop its targets from aliases, `cli targets
  remove <t> --yes` for each, `cli providers remove <p> --yes`, then `./setup.sh secret <VAR> --unset`. The status
  prints this recipe for an orphan provider (accepted by the owner, §11).

Helpers that live in files that go and are used by what stays move to the files that use them: `mayCall`
(`changekey.go:76`, used by `whatexists.go:82`), `read/readAll/unresolved` (`home.go:131-166`, used by
`firstrun.go:131,180`) and `userinfo` (`sendtraces.go:151`, used by `addproviders.go:244`).

`docs/reference.md` gains "From the console to the CLI" with this section's table, and `./setup.sh help` lists only
the subcommands that remain.

## 4. `./setup.sh`: the status

When everything is set up, `./setup.sh` at a terminal and `./setup.sh status` print this and exit 0:

```
StargAIte 0.1.0 · running · http://127.0.0.1:4000 · console 0.1.0

  Providers  openrouter, anthropic
  Aliases    main → openrouter/google/gemma-3-4b-it, then anthropic/claude-haiku-4-5
  Keys       my-app (main) · 60 rpm
  Budgets    instance 10.00 USD a month
  Traces     off

Needs attention
  ! target anthropic/claude-haiku-4-5 is not checked yet (1 paid call)
      ./setup.sh cli targets verify anthropic/claude-haiku-4-5 --max-output-tokens 64

Next
  ./setup.sh alias          another alias, or a fallback for one
  ./setup.sh key            a key for another app
  ./setup.sh cli usage show what was spent
  ./setup.sh cli --help     everything else
```

- **When it is "set up"** is today's rule (`task/home.go:97,127`): a container exists and there is at least one
  provider, alias and key. Otherwise `./setup.sh` at a terminal starts the first run, as today; without a terminal,
  no subcommand exits 2, as today.
- The facts are today's See what exists (`task/whatexists.go`), read with as few CLI calls as they allow (today 7 in
  sequence; `export`, `validate` and `version` give them in 3). Spend is not shown: the CLI does not report it
  outside `usage show` (§2 forbids changing the proxy); "Next" points there.
- **Needs attention** is every warning `validate` returns, `reasoning_undeclared` included, with `rules.Warnings`'
  words turned from task names into commands; a command that costs money says its paid calls. **Next** is
  `rules.Suggest` (`task/home.go:127`) printed as commands.
- Colour only for the state (green running, yellow not checked or stopped, red not reachable) and the `!`; the same
  text without a terminal or under `NO_COLOR`.
- No paid call, no network beyond the container; `--check` asks the clone's upstream for an upgrade, as today.

## 5. The guided flows

They are the first run and the subcommands of §3 that ask questions (provider, alias, key, remote, upgrade, restore,
uninstall, stop and restart). The look is the owner's direction A of 2026-11-26: stay in the terminal's
flow, as Claude Code does.

### 5.1 What the reader sees

- **Title**, printed once at start: `StargAIte console <version>`.
- **Header**, printed into the history when a task starts: the task's name in bold cyan, and `step N of M`.
- **Step bar** as today, styled: done steps green with ✓, the current one bold cyan, the rest dim.
- **Answers kept**: each answered question stays as one line, green `✓`, a short label dim, the answer (`✓ Alias
  main`). A secret shows `(hidden)`, a paid step `Check it` or `Not now`. When the frame is short, the oldest fold
  into `… 3 earlier`. When the task ends, the record stays in the terminal's history with the result line.
- **Selection**: the selected row is a bar the whole width (cyan background, bold); under `NO_COLOR`, reverse and
  bold, which Bubble Tea keeps without colour (`colorprofile@v0.4.3/writer.go`, `handleSgr`). The same bar on picks,
  confirms and paid steps.
- **Keys line** at the bottom of every question: `↑↓ move  enter pick  type to filter  esc back  ctrl-c quit`, each
  piece showing its own; key names cyan, words dim. Where Esc leaves (§5.2), `esc leave`.
- **Activity** (what a task says while working) is dim behind a `│` gutter; warnings yellow, errors red; output the
  reader asked for (logs, the key) in normal weight.
- **Picks**: `↑ 3 more` / `↓ 11 more` around the window; PgUp/PgDn, Home/End; typing filters.
- **Effort from a list** (G7): `no default` first, then `none`, `minimal`, `low`, `medium`, `high`, `xhigh`, `max`,
  `provider_default`, written in the console (it may not import `internal/domain`,
  `cmd/stargaite-console/imports_test.go:128`), with a test that the list matches the proxy's. `--effort` keeps its
  values; a wrong one is a usage error when it is asked, before anything changes.
- **G9**: an error of several lines prints each on its own line in the guided front and joined by `; ` in the plain
  front (`cmd/stargaite-console/main.go:312`).
- **No animation** (owner, 2026-11-19): the work piece shows its prompt and the seconds elapsed, no spinner.
- On 80×24 the question and at least five list rows fit.

### 5.2 Esc: back one question

The owner chose Esc = the previous question. Tasks are straight Go code that asks in order, so the UI **replays**:

1. While a task runs, `ui.UI` records each answer given at the terminal (question ID, item, value). Answers from flags
   or presets are not recorded.
2. Esc answers `ui.ErrBack` when there is a recorded answer and no change has happened in the current stage;
   otherwise `ErrLeave`, as today.
3. On `ErrBack`, the stage runs again from its start with the recorded answers minus the last as a queue; each
   question is answered from the queue when its ID and item match, after the same checks; the first that does not
   match, or the end of the queue, is asked. Lines said during a replay are not printed again. Esc during a replay is
   one more step back.
4. **A stage** is one `UI.Run`: a subcommand, or each part of the first run (provider, alias, key). Going back never
   crosses into a stage that already ended.
5. **Writes come last** in each stage (owner's choice, 2026-11-26): every question is asked before the stage's first
   change; Add providers, for one, moves its `providers add` (`addproviders.go:227`) after the key question. The first
   change marks the stage changed and Esc then leaves. A change is anything not on an **allowlist of reads**:
   `export`, `list`, `show`, `explain`, `validate`, `apply --dry-run`, `presets`, `version`, `telemetry status`, a
   provider's model list, the free key check. A paid step's "Check it" is a change, marked before its first call;
   `keys create` and `keys rotate` are changes.
   *As built (C68):* Make an alias adds its new targets (or sets a listed target's prices) before its paid step,
   whose count reads them as published, so from the paid step Esc leaves; asking it first would compute the calls
   from the plan (one per added target), left for later.
6. Secret answers are kept in memory for the stage's replay only and dropped when it ends.
7. **Reveal** (the key shown once) ignores Esc, and its first Ctrl-C warns that the key will not be shown again.

## 6. Code that goes

The tasks of §3 marked "Goes" and their tests, after the helpers of §3.2 move; `task/home.go` and the home loop in
`cmd/stargaite-console/main.go` (`guidedSession` runs one entry and returns); `proxy/replies.go` shapes and `host`
methods only the removed tasks read. The lint does not flag unused exported symbols, so the builder lists every
exported symbol of `internal/console` with no caller left (`host.EnvUnset` stays for `secret --unset`; candidates
include `proxy.TelemetryTest`, `rules.Fix` and reply types) and removes or keeps each by name in the step's commit,
with the line counts. `rules` keeps its `Held == "everything"` rows (Add providers and Make an alias hold warnings on
them, `rules/rules.go:30`, `addproviders.go:452`, `alias.go:745`), renamed to mean "shown by the status".
`tests/setup` drops the cases of removed tasks and gains `cli`, `secret` and the status.

## 7. The release

- A tag `v*` runs a release workflow: `stargaite` and `stargaite-console` for the four platforms `make ci-container`
  already cross-builds (linux and darwin, amd64 and arm64), a multi-arch image to `ghcr.io/<owner>/stargaite` (linux
  amd64 and arm64), `SHA256SUMS`, an SPDX SBOM of the image and of each binary, and keyless cosign signatures of the
  image and of `SHA256SUMS` (GitHub's OIDC; no key to keep).
- Every action pinned by commit hash; the release job alone has `packages: write` and `id-token: write`; it runs only
  on a tag the owner pushes, never on a pull request.
- **`setup.sh` from a release** (owner, §11): in a clone checked out at a release tag, `install` and `upgrade` use
  the tag's image, pulled by the digest that the release's `image.txt` names (listed in the signed `SHA256SUMS`) and
  tagged with the local name `compose.yaml` already gives it, so `STARGAITE_IMAGE` in `.env` is never written; and
  they download the tag's console binary, checked against `SHA256SUMS`, instead of building both. A checksum that
  does not match, or a download that fails, stops with exit 1 and builds nothing. Outside a release tag (a branch,
  `--rebuild`), it builds as today.
- `docs/` gains how to verify a release (`cosign verify` with the workflow's identity), and the README's Install
  section the release path first.
- The first tag is `v0.1.0`, made by the owner after phase 8 passes.

## 8. Presets checked live

A workflow, `live-presets.yml`, started **only by hand** (`workflow_dispatch`), never on a schedule, a push or a pull
request, in the repository environment `live`, which the owner creates before the first run and protects with a
required reviewer and deployments from `main` only.

- **Input**: which presets (default: every preset that is not local; one without its secret is skipped). A `plan`
  job, with no secret, checks the names against the catalog and gives one job per preset, all at once, each in the
  environment `live` and holding only its own key, in the environment of the one step that calls: GitHub looks a
  secret up by a computed name (`secrets[format('STARGAITE_LIVE_{0}_KEY', matrix.env)]`) only inside an expression,
  so a matrix keeps every other key out of the job's processes. The flow is `tests/live`, a Go program the workflow
  builds, so its tests run it against the mock provider.
- **Per preset** with a secret `STARGAITE_LIVE_<PRESET>_KEY` and a variable `STARGAITE_LIVE_<PRESET>_MODEL` (that
  provider's cheapest chat model):
  1. `stargaite serve --data-dir <tmp>` with an empty store and the key in the preset's `api_key_env`; the CLI reads
     the admin key it bootstraps through `STARGAITE_DATA_DIR` (`cmd/stargaite/serve.go:192-199`,
     `internal/cli/cli.go:375`).
  2. `providers add <p> --preset <p>`, `targets add <p>/<model> --kind chat` with no reasoning levels declared, so
     `targets verify <p>/<model> --max-output-tokens 16` makes **one** call (`internal/domain/verify.go:41`).
  3. `tests/contract -run TestUsage`, which builds its own proxy in process (`tests/contract/contract_test.go:74-151`),
     with its `STARGAITE_CONTRACT_*` variables derived from `providers presets --json` (base URL, protocol, provider
     block, and the target's `output_cap_param`): **two** calls (`:309-404`). `tests/contract` gains one variable,
     `STARGAITE_CONTRACT_MAX_OUTPUT_TOKENS`, sent as the output cap of its usage requests, so they stop at 16 tokens
     like the verify. It runs only when the verify passed.
- **Bounded by construction**: three calls per preset. The plan states at most `3 × <presets selected>` calls in
  the run's summary before any job that calls starts, and refuses more than 18 presets, counted as given and again
  once the default is taken (54 calls); each preset job states its three calls before its first.
  `timeout-minutes: 10` for the plan and for each preset job, which start together once approved, so a run takes
  about 20 minutes of running at most, the wait for the approval aside (GitHub has no settable timeout for a whole run, and a run waits up to 30 days for its approval);
  `concurrency` with `cancel-in-progress`, no retry. The real ceiling is each provider's key, which the owner creates
  with a spending limit where the provider offers one.
- **Skipped, never failed**: a preset without its secret or its model; one whose preset has no fixed base URL
  (`dashscope`) unless `STARGAITE_LIVE_<PRESET>_BASE_URL` is set; local ones (`ollama`, `tei`), always.
- **The result** is a table in the run's summary, a row from each preset job: preset, model, verify, usage, `passed`,
  `failed` or `skipped: why`. The log and the summary are public: of a failed call the flow prints the status and
  the error's type and code, never the provider's message. It changes nothing in the repository: removing an
  `untested` mark stays a commit the owner approves, citing the run.
- Announced in `docs/development.md` with its calls; the owner decides when to run it.

## 9. Speed

Measured on `61cdcb2` before any change and after each step, on CT 134 and with the render benchmark the guided
tests can run: the time from `./setup.sh` to the status printed (today: to the home's first frame) and to the first
frame of the first run, and from a key press to its frame. Styles are built once, not per frame; the frame stays one
string per change.

## 10. The ceiling

The console's production code (phase-7 §9's count: `.go` files without `_test.go` under `internal/console` and
`cmd/stargaite-console`) is capped at **10,000 lines** (owner, §11; 13,000 in phase 7), with §2's rule (no new proxy
feature adds console screens) as the guard against growth. The step that removes code (C66) lands first and is
measured, so the look and the back of §5 are built inside what is left; a step that would pass the cap stops and
says so to the owner.

Estimate, by file and helper, not compiled: the files that go hold 1,799 lines; net of the helpers that move and
with the home loop, replies, rules and host code that goes with them, about **1,900 go**. The status, `cli`,
`secret`, the fallback pick, the look and the back add about **900**. That leaves about **9,650**.

## 11. Owner's decisions (2026-11-27, 2026-12-09)

1. **Recipes accepted**: what the removed tasks did is done by the CLI commands and recipes of §3, printed by the
   status where it applies; only "add a fallback" stays guided (§3.2).
2. **Cap spending and Send traces go** to the CLI and `secret`.
3. **Install from a release**: a release checkout uses the signed image and the checksummed console binary (§7).
4. **The ceiling** is 10,000 lines plus the rule of §2.

The owner's decisions of 2026-12-09, for C69:

5. **The image at a release** is pulled as `<ref>@sha256:<digest>` from `image.txt` and tagged with the local image
   name the console already uses; `STARGAITE_IMAGE` in `.env` is never written (§7).
6. **No cosign in `setup.sh`**: `docs/release.md` documents the manual checks (`sha256sum -c`, `cosign verify-blob`
   with the bundle, `cosign verify` of the image, the exact identity and the regexp form), and recommends immutable
   releases and a ruleset that limits creating `v*` tags to admins, both settings with no code.
7. **The release job runs in the environment `release`**, which the owner gives a required reviewer before the first
   candidate (`docs/release.md`, "Cut a release").
8. **A failed download at a release tag** (404 or the network) exits 1 with the hint that `git switch -c <name>`
   builds from source; it never falls back to building. A checksum that does not match also exits 1 and builds
   nothing.
9. **`upgrade` at a release** only prints how to move to a newer tag (`git fetch --tags`,
   `git tag -l 'v*' --sort=-v:refname`, `git checkout <tag>`, `./setup.sh upgrade`) when the release that runs is the
   clone's: no new question or screen, and the console never fetches or checks out a tag.
10. **Candidates** are `vX.Y.Z-rc.N`, published as GitHub prereleases and kept; there is no `latest` tag.
11. **Two tags on one commit** (`v0.1.0-rc.1` and `v0.1.0`): at a release the version is the newest `v*` tag pointing
    at `HEAD`, a final release ranking above its candidates
    (`git -c versionsort.suffix=-rc tag --points-at HEAD --sort=-v:refname 'v*'`, the first that matches
    `vX.Y.Z[-rc.N]`), used wherever `setup.sh` uses `STARGAITE_VERSION` there, so the downloaded console's
    `--version` agrees; the console takes the same version as the clone's.

## 12. Ordered changes

| Step | What it builds | Done when |
|---|---|---|
| C66 | §3 and §6: removals and moved helpers; the status of §4 as the default; `cli`, `secret`; the fallback pick; help and reference | Speed of §9 no worse; `tests/setup` passes with the new cases; lines counted under the cap |
| C67 | §5.1: styles, header, answers kept, selection, keys line, activity, effort pick, G9 | Frame tests in colour and under `NO_COLOR`; one test per style role; §9 no worse |
| C68 | §5.2: recorded answers, `ErrBack`, replay per stage, writes last, the read allowlist | The tests of §13 pass; going back shown live on CT 134 |
| C69 | §7: release workflow, verify docs, README; `setup.sh` from a release | A release run on a `-rc` tag, its signatures checked with `cosign verify` |
| C70 | §8: the live workflow, the contract's output cap, docs | `live` created first, with its reviewer and `main` only; a run with no secrets that stops at "Waiting for review", then all `skipped`; then one the owner starts, with its calls stated first |
| C71 | `docs/changes.md`, README screens, the owner's run of the whole on CT 134 | The owner's run |

## 13. Testing

- Every row of §3 that goes has a `tests/setup` case running its replacement command or recipe.
- `cli`: arguments pass through unchanged, including ones with spaces; the exit code is the CLI's; works with and
  without a terminal, and after `remote` with TLS.
- `secret`: the value never appears in argv, output or logs (checked as `tests/setup` already checks secrets); a bad
  or reserved name refused; `.env` stays 0600; one recreate for several variables; the container sees the value;
  `--unset` removes it.
- Status: each warning code prints its command; nothing paid runs; same text under `NO_COLOR` and without a
  terminal; the "set up" rule matches today's.
- Back: from each question of Make an alias and Add providers to the one before, the answers before it shown; a replay
  whose read now answers differently stops at the first question that no longer matches; after a write Esc leaves and
  the write never runs again (counted on the fake proxy and host); "Check it" ends going back before its call; a
  secret is never printed by a replay; Esc never crosses into an ended stage of the first run.
- The live workflow: with no secrets every preset is `skipped`; the call count stated before the first call equals
  the calls made (counted on the mock provider by the tests of `tests/live`, in `make ci`).
- Live on CT 134 in tmux, with screen captures looked at (the owner's rule): the status, the first run with going
  back twice, `NO_COLOR=1`, `cli`, `secret`. No paid call is needed for these; one that is wanted is announced with
  its calls and cost first.

## 14. Left to the builder

The exact glyphs and label words, where the styles live (`ui/guided` or a small `ui/style`), how the replay queue
reaches the questions, the order of the status's rows, which said lines are output rather than activity, whether the
status prints through the plain or the guided front, and where each moved helper lands.
