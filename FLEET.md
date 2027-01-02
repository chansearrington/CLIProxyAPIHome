# FLEET.md — how this fork is used by the agent-os fleet

This is Chanse Arrington's fork of CLIProxyAPIHome. It runs one instance of Home on the Ark (an
Unraid server) as the central model router for the agent-os fleet. Everything upstream's
`AGENTS.md` says still applies; this file only adds the fleet-specific rules.

## Branches

- `main` and `dev` mirror upstream (`router-for-me/CLIProxyAPIHome`). Never commit fleet changes to
  them; fast-forward them from `upstream` only.
- `fleet` is the deployed line. It is `dev` plus the fleet's own fixes, rebased forward as upstream
  moves. The live image on the Ark is always built from a commit on this branch.
- A change meant for upstream gets its own `feat/…` or `fix/…` branch off `dev`, and a PR against
  upstream `dev`. Open upstream PRs from this fork today: #115, #116, #123 (ws-0002 plugin-login fix) and #124 (ws-0004
  plugin model-discovery fix, fleet commit `95ba2db`).

## Building and testing — the Ark only, always inside Docker

- No Go toolchain is installed on the laptop, and none should be. `go build`, `go vet`, `go test`
  and `gofmt` run only inside the `golang:1.26-bookworm` container on the Ark.
- Source, Go build cache, module cache and an output dir live on the Ark's data array under
  `/mnt/user/appdata/cpa-home-build/{src,gocache,gomod,tmp}` and are bind-mounted into the
  container by `/mnt/user/appdata/cpa-home-build/run-go.sh '<command>'`. That keeps every build
  artifact off the Ark's small Docker disk image (measured 2026-09-16: a full gofmt + vet + test +
  compile run grew the Docker disk by zero).
- Inside the container `/tmp` is an exec-enabled tmpfs (`--tmpfs /tmp:exec,size=3g`; 1g ran out of
  room linking cgo test binaries in parallel on 2026-09-30, measured in ws-0002), not a bind
  mount. Go's test temp dirs on the bind-mounted Unraid array (a FUSE share) hit "directory not
  empty" on cleanup and produced three false FAILs in `internal/cluster` on 2026-09-16; on tmpfs the
  full suite is clean. Docker's default tmpfs is `noexec`, which breaks `go test` outright, so the
  `exec` option is required. Write compile output to `/out/<name>` (the array), never to `/tmp`.
- `go vet ./...` reports exactly one finding on `fleet`: `internal/cluster/refresh.go:172:2:
  unreachable code`. It is upstream's (a duplicated `return` after an if/else), untouched by this
  fork, and present on `dev` too. Do not fix it here; a vet run whose only line is that one passes.
- The Dockerfile compiles with `CGO_ENABLED=1` (glibc-linked). A binary compiled outside the
  Dockerfile must use the same builder image and run on `debian:bookworm`; a static build is a
  deliberate change that must be documented, not an accident.
- The management panel is not in this repo (`internal/managementasset/static/` holds only a
  `.gitkeep`). A deployable image needs the panel mirrored from the running instance first. A binary
  compiled from a bare checkout ships a blank panel and is a smoke test only, never a deploy.
- `docker build` on the Ark is gated on the Ark's Docker disk having enough free space. The gate,
  the tag convention (`cpa-home:<upstream-version>-claude-fleet-<short-sha>`, Chanse 2026-09-24; earlier images used `1.0.72-claude-<line>-<sha>`) and the rollback procedure are
  in the agent-os repo: `docs/runbooks/cpa-home-build-and-rollback.md`.

## Deploying

- The Ark's `cpa-home` container is live for the whole fleet. A new image is deployed only on a
  decided `ship` card in the fleet Inbox, following the runbook above. Never restart or replace it
  ad hoc.
- Never stop the fleet's `cpa-home-node` services on the minis; restart in place only.

## Plugins (Home-managed)

- Plugins reach the nodes through Home's config (`plugins.configs.<id>` with a pinned `store`
  manifest); every node downloads and loads them, so access is fenced with channel groups, not
  per node. The GitHub Copilot plugin is the fork `chansearrington/cliproxyapi-copilot-plugin`
  (ws-0002; its `FORK.md` lists the patches it carries).
- The four minis run CPA **8.0.80** (SHA-256 `89387aaf…`). Home's announced rollouts moved them to 8.0.79 in the
  2026-11-20 02:00 CT window and to 8.0.80 in the 2026-11-21 window. Both went canary first, finished by 02:04–02:05 CT
  with `complete_required`, and left every node healthy. The optional MacBook has no `optional_window`, so Home never
  upgrades it; it was upgraded by hand to **8.0.80** on 2026-12-07 00:10 CT with the worker's `upgrade-node-core.sh`
  (8 s of 503s, no rollback; `.bak` kept for 8.0.69 and 8.0.67). The RTX also runs 8.0.80. Read versions from Home's `GET /fleet` `nodes`. On CPA ≤ 8.0.4, adding a new
  plugin while nodes ran made every node loop on "installed but not loaded" (CPA issue #6225);
  8.0.5+ carries the fix (`bfa5aed`). It is proven by upstream's regression tests, not yet by a
  live plugin add — watch the first one, and if a node still loops, restart it in place. Bumping
  the version of an already-loaded plugin hot-reloads cleanly with no restart.
- After a node restart, Home's `GET /nodes` shows a plugin as `skipped loaded` (library on disk
  already identical); that is healthy. Check for `loaded` + `reported_ok`, not `installed`.

## Live SQLite maintenance index

- On 2026-10-07, the usage-token-accounting maintenance query was measured at **3.18 s** on
  the Ark's approximately 150,000 usage rows, all already at accounting version 2. It scanned
  the full table every minute despite the existing version index. Home uses one SQLite
  connection; the scan delayed subscription heartbeats beyond the 3 s lifecycle timeout,
  disconnecting nodes and causing Claude Code 503s.
- The live database now has this additional index, applied under all four fleet-locks without
  restarting Home or changing its image:

  ```sql
  CREATE INDEX idx_usage_pending_token_accounting_v2
    ON usage(id) WHERE token_accounting_version <> 2;
  ```

  The parameterized maintenance query uses it, returns the same result, and took **0.027 ms**
  on the first check after creation. A synthetic check also verified that a late legacy row is
  still found. This is a persistent database tuning change, not yet an application migration;
  retain it when restoring or replacing the database, and reassess it when the accounting
  schema version changes. Rollback is `DROP INDEX idx_usage_pending_token_accounting_v2`.
- Pre-change backup on the Ark:
  `/mnt/user/appdata/cpa-home/data/backups/home-pre-pending-token-index-20261007T021207Z.db`,
  3,461,537,792 bytes, full integrity check `ok`, SHA-256
  `595c33ef8bb1baec302286c5719d035120f2a7d3da5a48e9cff4572c4987fc97`.

## Whole-day usage reporting indexes (ws-0051, deployed 2026-11-19 in ws-0054)

- The SQLite-only migration adds `idx_usage_dashboard_time_v1` and
  `idx_usage_dashboard_provider_time_v1`, covering aggregate fields in timestamp-descending,
  ID-ascending order. On the verified November 10 backup (3,050,397 usage rows), a whole
  November 8 day took **1.36–4.81 s** across all nine groupings and no/Codex/Claude provider
  filters, versus **3.34–15.21 s** before. Complete response fingerprints matched in all
  27 cases; all 34 non-null amounts in model/provider/credential groups also matched bit-for-bit.
- Identical column/order definitions took **175–240 s** to build in two runs, with approximately
  **889 MiB** peak sort temporary space and **1.74 GiB** permanent index space. The review
  added `_v1` to the names only; it did not change the measured column/order definitions.
  Every inserted or updated usage row now also maintains two wide indexes: extra disk space
  and write work are deliberate costs, not free acceleration. Current production is larger
  than this backup; these timings and space figures are not upper bounds.
- For ws-0054, build missing indexes only during stopped-Home startup inside the approved,
  announced outage, under all four fleet locks with fleet policy paused and independent direct
  recovery available. Never pre-build them on the running production writer during preparation.
  `CREATE INDEX` blocks SQLite writes, including ingestion and liveness; include the measured
  current-copy first-build time in the announced outage budget. Set both `SQLITE_TMPDIR` and
  `TMPDIR` to the data volume, never the production container's small `/tmp`, and reserve
  substantially more than the measured sort peak plus permanent growth. Compare complete
  `sqlite_master` definitions and `PRAGMA index_xinfo` against a freshly migrated isolated
  database. Names alone are not a definition check. With both definitions already present,
  the earlier measured migration was a **1.9 ms** no-op; that is not a first-build estimate.
- Rollback, only as an approved maintenance action, is
  `DROP INDEX IF EXISTS idx_usage_dashboard_time_v1;` and
  `DROP INDEX IF EXISTS idx_usage_dashboard_provider_time_v1;`. This restores the old query
  plans, not a fast whole-day query. A binary containing this migration recreates missing
  indexes at its next startup; coordinate any drop with the intended image/startup plan.
- This change does **not** claim to fix the 24-hour overview, health last-error lookups or the
  usage-record list. The all-provider overview improved from 42.40 s to 17.50 s but remains
  above the unchanged 10 s request budget. No production change occurred in ws-0051.
  See the [private evidence and maintenance review page](https://agents.thebearingtons.com/inbox/a/Eb56Hfumrq)
  (source: `docs/fleet/ws-0051-usage-aggregate-day.html`).

## Home 1.1.9 fallback source (ws-0054, deployed 2026-11-19 as `7091c86`)

The fallback retains the approved fleet baseline `945907b` (including PR #43's locked
status-toggle save and PR #45's model-alert scripts) plus PR #36 covering indexes and
PR #38 sparse legacy-row guards on the deployed 1.1.9 engine. A concurrent credential deletion
during a status toggle now reports an error instead of a silent success. Source and portable
snapshots remain **version 17**;
version 18 belongs to upstream's later dedupe schema and must not label this fallback.
The existing version-16/17 snapshot mappings and fenced Codex refresh runtime are unchanged.
SQLite installs the additive indexes idempotently at startup. Already-current PostgreSQL
17 installs the sparse indexes and repairs late legacy writes under the existing migration
and API-binding locks, without running full schema DDL. No Home 1.1.10, dedupe, Guardian
or refresh-engine integration is included. Deployed and accepted on 2026-11-19; see the November 19 section below.
The pre-existing deployed runtime's credential-reload fencing gap is not fixed by these indexes.

## Account additions

- User-selected rule (2026-11-07): give a newly added account the next highest priority
  number for its provider (`max(existing priorities) + 1`). Higher numbers run first.
  Leave every existing account's priority unchanged; do not renumber accounts to insert
  a new one near the fallback. Add shared accounts to channel group 1 and the existing
  CodexBar access-token sync, preserving Home's sole refresh-token ownership.

## Backup retention

- User-selected scope (2026-11-07): configuration-only changes use a targeted backup of
  the affected settings and access bindings, with a scoped rollback. Do not copy the
  full usage/history database for routine configuration edits. Full database snapshots
  remain appropriate for image upgrades, schema migrations and database maintenance.
- User-selected rule (2026-11-07): keep only the two newest verified Home database
  backup versions in `/mnt/user/appdata/cpa-home/data/backups`, across all operation
  names. Keep at most two versions of each other backup/archive type. A new database
  snapshot counts only after its integrity check and checksum complete successfully.
  Remove obsolete SQLite sidecars and logs with their superseded snapshots. This rule
  supersedes older workstream instructions to retain individual historical backups.

## Secrets

- Nothing in this repo may contain the Home management password, any node's `home_jwt`, an API
  key, or an OAuth token. Test fixtures use obviously fake values.

## Current verified runtime (ws-0037 account-status deploy, 2026-10-30 UTC)

- Home is `cpa-home:1.1.1-claude-fleet-897d9c6`, immutable image
  `sha256:c0bd56efb239136db6f2fad35235b59470e147dda48480d1a24fdae5fe925766` (ws-0037): non-blocking model errors
  no longer make an otherwise active account show error. The enabled quota-healthy account status data, all five
  nodes, both model families' real traffic and all 64 unchanged panel assets were verified after cutover. See
  [deployment evidence and limits](docs/fleet/ws-0037-account-status-deploy.md). The prior ws-0034 behavior remains:
  blocked credentials are
  re-checked hourly and a healthy check lifts the stale block; idle credentials are re-checked every 6 h and after
  a saved reset; container log keep is 10 x 50 MB. Current image-only rollback target is the immediately preceding
  `cpa-home:1.1.1-claude-fleet-c632a78`
  (`sha256:fe690fc3094b17741ba6e7c96c693006cf99be39f9cff5accdbc15a1f60a4863`).
  Source integrates released upstream 1.1.1 and preserves all deployed fleet patches, including Claude refresh safety,
  serialized SQLite configuration updates and four read-only dashboard connections.
  The ws-0014 quota correction treats Claude utilization consistently as percentages, so
  1% used no longer appears 100% used and exhausted.
  The ws-0015 Linux subscription transport bound prevents unacknowledged heartbeat data
  from keeping a dead node's membership alive through the kernel's long retry window.
- All five nodes report CPA 8.0.43 and healthy membership, with Copilot 0.3.7 loaded and `reported_ok`
  (Home `/fleet` and `/nodes`, read 2026-10-26 02:00 UTC). Home's automatic patch rollout carried them there
  from 8.0.29 (ws-0030, ws-0031); the last hand-verified restart-in-place rollout (8.0.29) passed each node's
  native Claude/Codex/Copilot completions, protected-key fences and Home usage attribution.
- Shared Claude order is automatic: the decision-979 apply job (`/boot/config/plugins/dynamix/auto979.cron`,
  every 5 minutes) puts accounts with weekly room first, soonest renewal first, then full accounts, then active
  holdouts from `fleet-jobs/979.json`, then the reserve (Gmail). Read the live order from the job log
  (`fleet-jobs/979-apply.jsonl`) or `GET /credentials`; do not hand-edit priorities, which the job reverts. To keep
  an account low until a date, set a holdout `until` in `979.json` under `979.lock` (Moxy, 2026-12-02, until its
  12-04 renewal). Microsoft (1) remains Chanse-only emergency fallback; it is signed out and Chanse chose
  (2026-12-02) to leave it that way. All six keys and five nodes selected Hyper Rally in the ws-0025
  routing proof while higher-priority accounts were unavailable; native Opus also passed.
  Earlier proofs selected Moxy (ws-0017), Developer (ws-0016) and Lara (ws-0015).
  Eleven shared Claude accounts and the private Microsoft fallback are in CodexBar with
  Home access-token sync every 120 seconds; selection now follows the MacBook/key-6 latest
  successful Claude request. Home alone owns refresh tokens.
  On 2026-11-05, repaired the local Claude sync so expired Home access tokens cannot block
  authorized accounts. Nine Claude accounts and all four Codex accounts pass live usage;
  HypeSports Claude and Microsoft Claude are currently disabled/unauthorized in Home and need
  reauthorization there. All eleven Claude mappings remain and retry every 120 seconds.
  [CodexBar sync recovery](docs/fleet/ws-0039-codexbar-sync-recovery.md).
  The in-place OAuth Reconnect feature is deployed and verified on image `4cdbc4b`.
  [Verified artifact and cutover handoff](docs/fleet/ws-0040-credential-reconnect-acceptance.md).
  CodexBar is now 0.83.0; eleven Claude mappings are retained. Hotmail's OAuth
  usage and provider-backed Pro quota are verified. Its shared binding is 28; all six original
  keys pass Sonnet, and an isolated new-account key passed Sonnet/Opus on the four running nodes.
  Lara's separate post-upgrade setup was completed physically; her Workbench, gateway and CPA
  node are restored, all five memberships are healthy, and Lara passed native Sonnet through her
  own node (usage 1811514). [Hotmail acceptance and desktop recovery](docs/fleet/ws-0035-hotmail-claude-shared.md).
  The ws-0026 local freeze mitigation still disables CodexBar's optional OpenAI Web Extras and
  quota-warning sounds, avoiding captured WebKit/audio main-thread blocks. Silent warnings,
  all ten Claude account entries, token sync and automatic account following remain enabled.
  Fresh native Codex defaults to CPA, executes a real shell tool and shows no daemon mismatch.
- CPA 8.0.27 corrects the node's second availability check after Home dispatch. A canceled
  Claude request with no retry deadline no longer makes the node skip Home's eligible
  higher-priority credential. Higher numeric priorities run first; Microsoft at 1 remains last
  among eligible accounts. At the ws-0020 daytime acceptance all seven shared accounts were
  genuinely quota-blocked: all six keys passed native Codex; Chanse's Claude/Copilot backup
  requests passed and the other five keys preserved their quota/private-provider fences.
  [Verified correction and rollback record](docs/fleet/ws-0020-claude-priority-node-filter.md).
- SQLite's writer remains single-connection. Dashboard reads use a separate bounded read-only
  pool so they cannot queue scheduler/heartbeat operations behind analytics. The tested 24-hour
  overview now exceeds the unchanged query budget on both old and new images; the one-hour
  overview passes, and 24-hour aggregates, usage records and request events pass. This existing
  scaling limit remains a separate optimization follow-up, not a claimed update regression or fix.
- Retain the verified fresh production backup and each node's `cli-proxy-api.8.0.7.bak`.
  The historical ws-0011 image-only Home rollback target is immutable ID
  `sha256:76499632b410686ec14a68abbd26360369bd82cbace1ed77bc4617a2c207ba72`.
  The earlier major-upgrade rollback is recorded in ws-0011.
  Do not restore a stale database over newer rotating OAuth authorizations.
- Evidence: [upgrade record](docs/fleet/ws-0011-upstream-fleet-upgrade.md).
  Plain-language offline guide: [what changed](docs/fleet/ws-0011-updates.artifact.html).

- Latest account sharing, quota correction, backup, rollback, and UI instructions:
  [Developer Claude record](docs/fleet/ws-0014-developer-claude-shared.md).
- Reboot-related empty 503 diagnosis, reconnect fix, latest backup/rollback, and system key:
  [reconnect record](docs/fleet/ws-0015-claude-reboot-reconnect.md).

- Latest shared account, five-account CodexBar sync, backup and UI instructions:
  [Chip Claude record](docs/fleet/ws-0016-chip-claude-shared.md).

- Sixth shared account, immediate scope activation and actual Moxy routing proofs:
  [Moxy Claude record](docs/fleet/ws-0017-moxy-claude-shared.md).

- Automatic menu-bar account selection, private fallback mapping, and manual-mode instructions:
  [CodexBar routing follow record](docs/fleet/ws-0018-codexbar-follow-claude.md).

- Account 82, eight-account CodexBar setup, visible menu order, and timestamp runtime fix:
  [82 Claude record](docs/fleet/ws-0019-82-claude-shared.md).

- Codex renewal without losing settings, permissions or history:
  [identity-preserving reauthorization record](docs/fleet/ws-0021-codex-authorization-preserve-identity.md).

- Automatic Claude subscription badges, source mapping, validation and image rollback:
  [plan badge record](docs/fleet/ws-0022-claude-plan-badges.md).

- Current update, verified 900,341-token Sol request, client versions, panel, rollback and known dashboard limitation:
  [ws-0027 deployment record](docs/fleet/ws-0027-latest-sol-context.md).
  Plain-language [latest update guide](docs/fleet/ws-0027-updates.artifact.html).
  Claude Code now offers **GPT 6.1 Sol — High · 1M**, model `gpt-6.1-sol(high)[1m]`,
  with high reasoning and 900K automatic compaction. All five Claude Code clients are 2.1.300.

- Since 2026-10-15 15:30 UTC, Vanderblooms and Hyper Rally also have fresh **Max 20x**
  Home badges: all nine shared Claude subscriptions are verified Max 20x; private Microsoft
  remains Enterprise. All ten CodexBar Claude display names and sync mapping labels are
  their email addresses. Account UUIDs, tokens, ordering, priorities and permissions are
  preserved. [Plan/label verification](docs/fleet/ws-0028-max20-email-labels.md).

- Since 2026-10-18 (after the 05:53 UTC backup, ws-0033), shared Codex order is `acct-90c281` (Gmail, priority **4**, binding 23),
  `acct-f4ba26` (HypeSports, priority **3**, binding 24), `acct-fdfbfe` (Developer, priority **2**,
  binding 26), then `acct-126999` (Hotmail, priority **1**, original UUID/binding preserved); priorities
  re-read from Home 2026-10-26. At each addition all six original keys passed native Codex requests (served by the
  top account); at the third and fourth additions all five nodes also passed with a temporary key
  bound only to the new account.
  At ws-0033 (2026-10-18) CodexBar monitored all four with Home-owned access-token sync, following successful
  MacBook/key-6 Codex usage every 120 seconds (not re-checked since). Home alone owns refresh tokens; native Codex auth and all ten Claude
  mappings remain intact. Verification and rollback:
  [second](docs/fleet/ws-0029-second-codex-account.md),
  [third](docs/fleet/ws-0032-third-codex-account.md),
  [fourth](docs/fleet/ws-0033-fourth-codex-account.md) Codex account.

- Current model-menu/node currency: all four OpenClaw gateways expose the 55 shared current
  CPA models, including Opus 5.5 and Sol 6.1. All five nodes run CPA 8.0.43 (Home-reported, 2026-10-26).
  Home now owns catalog sync and guarded patch rollout through its DB-backed `/fleet` API;
  the initial laptop coordinator from ws-0030 is retired.
  User-confirmed defaults are Sol 6.1 for Moxy/Chip and Opus 5.5 for Lara/Hyper;
  corresponding fallbacks are updated. Existing session pins stay intact. OpenClaw core remains 2026.9.4.
  [Current Home automation and pause instructions](docs/fleet/ws-0031-home-native-fleet.md).

## Home-owned fleet maintenance

The laptop fleet coordinator is superseded by Home's DB-backed `/fleet` control plane and
certificate-bound node-local executors. See [Home-native migration](docs/fleet/ws-0031-home-native-fleet.md).
The always-on canary/required nodes continue while the optional MacBook sleeps. Model defaults
remain explicit operator choices; menu sync does not promote generations automatically.
Before manual fleet maintenance, take the decision-979 hold (`flock …/fleet-jobs/979.lock touch …/fleet-jobs/979-HOLD`, see [ws-0055](docs/fleet/ws-0055-auto-979.md); remove it after acceptance), pause Home fleet policy and let any active task finish/reconcile,
then follow the normal fleet-lock procedure. Do not install a competing laptop coordinator.

## November 6 Home recovery

Home 1.1.8 fleet image `87210da` is deployed and accepted. SQLite index creation had
exhausted the production container's 64 MB `/tmp`; Compose now places SQLite temporary
files on the data volume. All five nodes and all six keys passed live acceptance,
account/access/history preservation checks passed, and the saved maintenance policy
was restored. See [upgrade and recovery evidence](docs/fleet/ws-0041-home-118-recovery.md).

## November 7 account setup and backup policy

Character8201 (`character8201@gmail.com`) is shared at priority **12** (binding 30),
with every existing priority unchanged. All six original keys and all five nodes passed
native Claude requests attributed to the new account; Sonnet and Opus passed. CodexBar
has twelve Claude mappings and follows this account from MacBook/key-6 usage. Main and
fleet are synchronized with upstream main and pushed. Configuration-only changes now
use targeted configuration backups; the backup directory retains two verified database
snapshots and at most two versions of each other backup type. See the
[account setup and retention record](docs/fleet/ws-0042-character8201-claude-shared.md).

## November 9 urgent account addition

`chip.bullard@outlook.com` is shared at Claude priority **13** (binding 31), with all
existing priorities unchanged. All six keys passed Sonnet and key 6 passed Opus through
the MacBook node; all seven usage records identify the new account. Only a 13 KB targeted
configuration backup was created. Maintenance was restored and locks released. This request
was scoped to CPA Home. See the [account record](docs/fleet/ws-0043-chip-outlook-claude-shared.md).

## November 10 Fable 5.2 and Claude Code catalog sync

Fable 5.2 now serves through all five nodes and all six original keys. Home's DB-backed
`upstream.claude.header-defaults` sets the measured Claude Code 2.1.300 software baseline
(SDK 0.128.0, runtime v26.3.0), fixing the upstream 2.1.280 rejection without rebuilding nodes.
The override controls both software headers and the signed billing version. Do not diagnose
future version-gate failures from the fallback literals alone; inspect the configured baseline.

All five machines use fleet-worker bundle `80bc72a639456aed`. Home's existing catalog tasks
now reconcile Claude Code's picker alongside OpenClaw, including Claude-only laptops. Generated
entries select the newest native Fable/Opus/Sonnet/Haiku family from the caller's own model
catalog, excluding encoded provider aliases. Defaults and custom options are preserved;
operator edits to generated rows are retained. The worker does not edit first-party caches.
All twenty focused tests pass on Ark; native Claude Code confirms Fable 5.2 with a 1M window.
See the [reviewed plan and deployment evidence](docs/fleet/ws-0045-fable52-fix.md).

Home scheduled and accepted the new MacBook Claude-only catalog target at 2026-11-10
16:32:56 UTC (task `cc3787e9-10ce-4668-a3a4-992f6f499103`). Normal maintenance policy is
restored; all four operation locks are released and all five nodes remain healthy.

## Upgrade recovery requirement (November 10)

The user explicitly requires that upgrades never strand the agent behind a failed CPA Home.
Before a manually initiated disruptive CPA/Home cutover, positively test an independent direct
OpenAI/operator recovery route and keep it available through acceptance. The recovery controller
must use SSH/Docker/launchd independently of model inference. Rehearse production mount/tmpfs
constraints, preserve both SQLite temp-directory environment variables, and allow measured full
startup time. Verify credential-refresh journal/fence safety during rollback, not only database
readability. Do not copy Home-owned refresh grants into a local fallback client.

At the November 10 review, Home is 1.1.8 and all nodes are 8.0.58; stable targets are Home 1.1.9
(schema 17) and CPA 8.0.64. Moxy records repeated `rollback_not_ready` attempts for 8.0.61/63/64.
Diagnose and prove the updater/rollback path before another retry. This review did not change
runtime policy or deploy anything. See the [assessment](docs/fleet/ws-0046-upstream-review-nov10.md).


## November 10 upstream upgrade accepted (ws-0047)

Home **1.1.9** (`cpa-home:1.1.9-claude-fleet-44a3c27`, immutable image `41924ea4…`) and
all five CPA **8.0.64** nodes are deployed and accepted. Home PR #32 and agent-os readiness
PR #850 are merged and independently reviewed. A real Moxy rollback/re-upgrade, isolated
schema/startup rehearsals, 22 final native fleet requests with usage attribution, both native
Claude Code generations, panel assets, data preservation and direct OpenAI recovery passed.
The temporary Claude software-version header override was removed after node acceptance;
No account priority or access scope was changed. Maintenance is restored and parent locks released.

Rollback must retain the current database and rotating credentials. Before starting the old
1.1.8 refresh engine, disable automatic restart first, freeze/kill the candidate and wait until it is
stopped and unpaused, then verify that the live WAL-aware `codex_refresh_journal` is empty. Do not
resume the candidate between that check and the old-image start. A missing/unreadable/nonempty journal forbids that
old-image path; recover with the journal-aware new image. Never restore an older full database
snapshot over current authorizations. The two retained DB snapshots are Nov 10 pre-1.1.9 and
Nov 6 pre-1.1.8; ordinary configuration changes still require targeted backups only.

Full evidence, recovery launcher/expiry, first-attempt limitations and deployment-check corrections:
[`ws-0047-upgrade-119-8064.md`](docs/fleet/ws-0047-upgrade-119-8064.md).

## November 13 Home save fix + 503-burst fix (ws-0048)

Home is **`cpa-home:1.1.9-claude-fleet-13860b9`** (immutable image `0a4c3a7c…927c018`). Same schema
as 44a3c27, plus PR #34 (a panel priority/note save no longer writes back a stale sign-in) and PR #35
(the dashboard capabilities probe runs on the read pool, not the single writer; this is the cause of the
Nov 13 empty-503 bursts). Accepted 2026-11-13 19:47 CT with no rollback. Image-only rollback target:
`cpa-home:1.1.9-claude-fleet-44a3c27` (`41924ea4…`).

- **Node auto-patch updates are OFF** (`patch_updates=false`, Chanse 2026-11-13). Upgrades must be
  scheduled and announced in advance, not silent. Catalog sync stays on hourly. Do not turn patch
  updates back on until the scheduled-upgrade work (ws-0050) ships.
- ~~A Home restart takes about 5.5 minutes~~ Fixed by ws-0054 (2026-11-19): a restart now reaches
  "schema migration completed" in about 1 s. Only the first start of a new index build is slow.
- **Independent recovery route:** `~/.cpa-recovery/claude-direct` on the MacBook starts Claude Code
  straight to Anthropic, using a healthy Home account's current access token read over SSH. It works
  with Home down and never reads a refresh token.

Evidence: [ws-0048 deploy record](docs/fleet/ws-0048-home-13860b9-deploy.md),
[503 diagnosis](docs/fleet/ws-0049-503-bursts.md),
[scheduled-upgrade research](docs/fleet/ws-0050-scheduled-upgrades-research.md).

## November 15 Home database off the share layer (ws-0053)

Home's compose now binds `/mnt/cache/appdata/cpa-home/{cluster.yaml,data,logs,plugins}` directly, **not**
`/mnt/user/...`. Through Unraid's FUSE share layer (`shfs`), the hourly mover, Duplicacy checks and Plex
starved Home's single SQLite writer. Node heartbeats lapsed and the relay refused about 9.6 % of requests
on 11-15. `appdata` is cache-only, so the files are identical. Every process that opens the live DB (the
recovery launcher, backup/reorder scripts) must use the same `/mnt/cache` path; never mix FUSE and direct
paths on a live SQLite WAL database. [Record](docs/fleet/ws-0053-home-direct-disk.md).

## November 17 GPT 6.2 Astra and Sol (temporary model list, reverted)

OpenAI released `gpt-6.2-astra` and `gpt-6.2-sol` on 2026-11-17, and all our Codex accounts offer them (checked
through Home's `/requests/api-call` against OpenAI's own Codex model list). The official CPA model list
(`router-for-me/models`) did not have them yet, and CPA only serves models on that list. Home's `models` config now
points `catalog` and `codex-catalog` at the fork `chansearrington/models`, branch `fleet`: upstream plus the two
entries (Codex client entries are OpenAI's own; general entries clone `gpt-6-astra` / `gpt-6.1-sol`). Verified the
same day: Home lists both, and all five nodes list them and returned 200 for one request on each model.

**Reverted the same day (16:36 CT):** upstream added both models, so the override was removed with
`DELETE /v8/management/config/models`. Home again follows the official list; Home and all four minis still list
both models and served `gpt-6.2-sol`. The fork `chansearrington/models` is no longer referenced by Home.

## November 19 Home upgrade (ws-0054)

Home is **`cpa-home:1.1.9-claude-fleet-7091c86`** (immutable image `43bac183…cf35bf8`): the ws-0048 line
plus PR #36 (whole-day usage indexes), corrected PR #38 (sparse indexes; the two startup backfills no longer
rescan whole tables) and PR #43 (status toggle can no longer silently drop a disable). Schema stays 17.
Nodes stay on CPA 8.0.69. Image-only rollback target: `cpa-home:1.1.9-claude-fleet-13860b9` (`0a4c3a7c…`).

- **First start builds four indexes** on the 46 GB database: 8.5 min (10:48–10:56 CT). Later restarts take
  about 1 s to finish migrations.
- **Outage was 10:48–10:56 CT as planned, then 11:03–11:45 CT by mistake.** The readiness check compared the
  new container with the deleted old one and failed a healthy Home; the automatic rollback stopped it and then
  refused to start the old image because `binhex-krusader` (`/mnt`) and `claude-code` (`/`) have broad writable
  host mounts. Chanse started the container by hand at 11:45. Both checks are fixed in the manual (PR #48).
- **Accepted after recovery:** exact reviewed schema with all four indexes; every account, key, setting and
  history row matched the pre-upgrade snapshot; all 1,058 panel files byte-identical; all five nodes healthy
  with Copilot loaded; native Claude Haiku and GPT 6.2 Sol requests through all five nodes joined to usage,
  60 s stable. Fleet policy restored exactly; `patch_updates` stays false; restart policy `unless-stopped`.
- **Backups (two newest verified):** HOT `/mnt/disk18/cpa-home-disaster-backups/ws0054-hot-20261119T154551Z/`
  (46,233,739,264 B, FULL integrity ok, SHA matched on both devices) and COLD
  `data/backups/home-cold-ws0054-20261119T164721Z.db` (quick, SHA and FULL integrity PASS). The Nov 6 and
  Nov 10 snapshots were removed under the two-version rule.
- The Claude Code model menu on all five machines now lists only 1M-context options and adds GPT 6.2 Sol
  (Medium/High) and GPT 6.2 Astra High at `[1m]` (Chanse). Home's listed context sizes (272K/500K) are
  catalog labels, not limits; `[1m]` in the session model sets the window.

Record: [ws-0054 deploy record](docs/fleet/ws-0054-home-7091c86-deploy.md).

## November 19 evening: Home 1.1.10 (ws-0062)

Home is **`cpa-home:1.1.10-claude-fleet-97804d6`** (image `d04a1857…`): upstream 1.1.10 merged into the fleet line
(PR #54, two independent review rounds), plus PRs #49, #51, #52, #55 and #56. Schema 17 → 19, which adds the usage
dedupe key and its sparse pending index. Deployed 2026-11-19 with the leads paused by the Hype Orchestrator.

- **Outage 21:50–22:10Z (20 min), no rollback.** A stop-time snapshot took 70 s:
  `data/backups/home-pre-1110-20261119T215033Z.db`, an exact copy because Home was stopped. The first 1.1.10 start
  ran its one-time dedupe over ~4.1 M usage rows in **1,123 s**. Later starts skip it: zero rows are pending.
- **Accepted:**
  - 5/5 nodes healthy;
  - 21/21 accounts, matching the snapshot;
  - panel 200;
  - 112 requests after start with 0 failed;
  - no fences or stalls.
- **Rollback:** stop Home, restore that snapshot, and use `cpa-home-build/ws0062/docker-compose.old.yml` (7091c86).
  This is only valid before new authorizations accumulate. After that, use the journal-aware new image with the
  current DB.
- **Scheduled, announced node upgrades are ON** (ws-0050/ws-0060):
  - Home sends notices with `FLEET_ANNOUNCE_TOKEN` (in `.env`) to the Ark receiver at `100.110.133.6:8766`
    (User Script `cpa-fleet-announce`, run at array start).
  - The MacBook launchd job `com.cpa-home.fleet-announce` relays them to the Hype Orchestrator.
  - Node patches roll only in announced 02:00 CT windows, canary first.
  - The MacBook is an optional node with no `optional_window`, so it does not auto-upgrade.
- Full-size rehearsals must never copy or delete a DB-sized file on `/mnt/cache` while Home is live. That caused
  relay errors on 11-19 at 20:16Z.

## December 3: Hyper's RTX, the first Linux node (ws-0063)

`hyper@hypers-rtx` (Omarchy Linux, **aarch64**, Tailscale `100.93.222.50`) is the sixth node:
Home node `695d7cc4-3138-4c50-94e7-e07c71782bad` "Hyper’s RTX", client key **12** (user Hyper,
channel group 1 only, no Copilot/Microsoft). CPA 8.0.80 `linux_aarch64` runs as the systemd
**user** unit `cpa-home-node.service` (linger on, journald logs) with the same wrapper and ports
(18317/18319) as the Macs. Claude Code and Codex on the RTX go through it.

- Every plugin in Home's manifest must ship a `linux/arm64` artifact: CPA exits at startup when
  its platform is missing. Copilot 0.3.7 now lists three artifacts; the plugin fork builds
  arm64 in CI for future releases (PR #4).
- **Home is `cpa-home:1.1.10-claude-fleet-464f43a`** (image `f3de5454…`), deployed 2026-12-03 07:30 CT.
  It is the ws-0062 line plus PR #60 (Linux fleet nodes: per-platform release assets and a systemd worker).
  The schema is unchanged, so this was an image-only swap. Home was down for 6 s, with no rollback. Image-only rollback:
  `cpa-home-build/ws0063/docker-compose.old.yml` (97804d6).
- The RTX is a **required** fleet node (Chanse: "like the minis"), so a failed RTX upgrade holds the
  rollout. Its worker `cpa-home-fleet-worker.timer` (systemd user timer, 60 s) reports
  `linux/arm64`. It touches only `~/.openclaw/services/cpa-home-node` and the Claude Code model menu
  (agreed with the Hype Orchestrator).
- Hype notices go **only** to the Hype Orchestrator, never straight to lead sessions.

Record: [ws-0063 RTX node](docs/fleet/ws-0063-rtx-node.md).

## December 5–7: MacBook relay bursts and follow-ups

- The Hype Orchestrator's relay alarms (Dec 3–5) were all the MacBook node losing Home: a lid-close sleep with
  Amphetamine running (Dec 5 00:58–01:18 CT, with "Dark Wake Thermal Emergency" sleeps), short network drops
  (7 s), and a Tailscale self-update that stopped the tunnel for 26 s (Dec 5 21:15 CT). The node then answers an
  empty 503 at once until it reconnects.
- Fix built (Chanse approved 2026-12-06), not deployed: CPA fork branch `chansearrington/CLIProxyAPI`
  `fix/home-reconnect-wait` @ `635d579`, submitted upstream as
  [router-for-me/CLIProxyAPI#8934](https://github.com/router-for-me/CLIProxyAPI/pull/8934). A previously connected node holds up to 256 requests for up to 30 s
  for Home to reconnect, without reading their bodies; the rest keep today's 503. Known limit: a fully uploaded
  HTTP/1 request whose client already left can still be dispatched (documented in a test). It applies cleanly to
  8.0.80 and 8.1.17. Home only rolls out official releases, so it reaches nodes via an upstream PR, then a release,
  then Home's reviewed rollout.
- Upstream CPA is at 8.1.18; Home holds 8.1.x as `release_requires_review` (a minor-version jump). **Do not approve
  8.1.x yet:** its built-in Copilot provider takes over from the plugin and does not read the plugin's stored sign-in,
  so Copilot would break. Every node stays on 8.0.80 until Copilot is moved to the built-in provider.
- Chanse decided on 2026-12-08 (review page `k0BGEqeGzx`):
  - Wait about a week (until about 2026-12-15) for upstream to accept #8934. Fleet-built CPA versions
    (`8.0.80-fleet.N`) get built only if upstream declines or goes quiet. Until then the short 503 bursts continue.
  - If fleet versions get built, each one publishes automatically once its build and tests pass, with no manual
    approval. (I recommended a GitHub approval click instead.)
  - **Superseded 2026-12-22 (Chanse):** upstream went quiet after 12-17, but Chanse chose **not** to build fleet CPA
    versions: the short 503 bursts aren't worth carrying a fork. The fix reaches the fleet only if upstream merges and
    releases #8934.
  - Plan the Copilot move to the built-in provider now, without changing anything live.
- Copilot decision (Chanse, 2026-12-09, review page `DVSeRFTtjA`): Home's usage shows Copilot was used only through the
  MacBook node: 550 requests from 09-30 to 11-03, 242 of them failed, plus 4 test requests per mini on 10-08. It has
  not been used since 2026-11-03. At the 8.1 move, **turn Copilot off**: disable the plugin config and the legacy
  Copilot credential, and delete neither. If Chanse wants Copilot back later, add the built-in (native) Copilot
  sign-in to fleet Home (about 1–2 days of work) and have Chanse do one fresh GitHub sign-in. Don't convert the old
  credential in place. Background: CPA 8.1 prefers its native Copilot executor. Plugin 0.3.7 doesn't declare
  `executor_auth_providers`, so a Home-side `executor_plugin` override can't keep it in use
  (CPA 8.1.18 `internal/pluginhost/executor_route.go:211–222`). Upstream Home 1.3.1 isn't a drop-in: schema 21,
  no fleet updater, no Reconnect, no Copilot quota.
- Key 12 is in 1Password SKYNET as "CPA Home access — Hyper's RTX".
- Home's database was 74 GB on 2026-12-06 (46 GB on 11-19, about 1.5 GB a day, mostly usage rows). Chanse chose
  to keep all history for now; revisit at about 150 GB.

## December 21: Claude Opus 5.6 and Sonnet 5.6 (temporary model list)

- Anthropic released `claude-opus-5-6` and `claude-sonnet-5-6` (both 1M input, 128K output, adaptive thinking
  only, effort low to max). Our Claude accounts list them (Anthropic's `/v1/models`, read through Home's
  `/requests/api-call`). The official CPA model list (`router-for-me/models`) does not have them yet.
- Same route as GPT 6.3 Astra: Home's `models` config points `catalog` and `codex-catalog` at the fork
  `chansearrington/models`, branch `fleet` (`582a467`, upstream `0a76088` plus the two entries). The entries clone
  upstream's `claude-opus-5-5` / `claude-sonnet-5-5`, with Sonnet 5.6 given Opus's thinking settings because Anthropic
  reports no disabled or between-tools thinking for it. There was no override before, so the rollback is
  `DELETE /v8/management/config/models`.
- **Reverted the same day (19:07 CT):** upstream added both models (with the same 1M/128K and adaptive-only thinking),
  so the override was removed with `DELETE /v8/management/config/models`. Home again follows the official list. A
  minute later Home and all six nodes listed both models, all six answered a real request on each, and all six Claude
  Code menus still showed Opus 5.6 and Sonnet 5.6. The fork `chansearrington/models` is no longer referenced by Home.
- Verified the same day: Home lists both, and all six nodes list them and answered a real request on each. Claude
  Code 2.1.354 on the MacBook ran `claude-opus-5-6[1m]` and `claude-sonnet-5-6[1m]`.
- Claude Code menus: Home's catalog task replaced the Opus 5.5 and Sonnet 5.5 rows with 5.6 on five machines by
  itself. On the RTX it kept the 5.5 rows as custom rows (they had been hand-saved with the Astra/Neon edits), so they
  were removed by hand (backup `settings.json.bak-claude56-*`); the task left that alone afterwards. The MacBook's
  default model moved from `claude-sonnet-5-5` to `claude-sonnet-5-6`. All four minis' OpenClaw menus list both models.
- OpenClaw agents (Chanse, 2026-12-22): every agent default or fallback that named `cpa-gui/claude-opus-5-5` now names
  `cpa-gui/claude-opus-5-6`. Lara and Hyper default to Opus 5.6; Moxy and Chip keep Sol 6.1 with Opus 5.6 as a fallback
  (also Moxy's and Chip's librarian and Chip's main agent). The gateways hot-reloaded the change at 06:24Z with no
  restart. Opus 5.5 stays in the menus, and existing session pins are untouched. Backups: `openclaw.json.bak-opus56-*`.

## December 23: Ark helper client key (decision 1585, HYPE-16119)

- Home client key **13**, "Agent OS — Ark helpers" (user Chanse, channel group 1 only), is used only by the Ark helper
  container, so its use shows on its own and can be cut off alone (`DELETE` that one key). The value lives only in
  `/mnt/cache/appdata/ark-helpers/secrets/cpa-client-key` on the Ark (root, mode 600, folder 700; not `/root`, which
  Unraid keeps in RAM). Tested 08:37Z through the MacBook relay on Haiku 5.5 and Sol 6.2.
- **Ark relay (7th node, Chanse approved in session 2026-12-23):**
  - **Setup:**
    - Container `ark-helpers-relay` runs the official `eceasy/cli-proxy-api` v8.0.80, pinned by digest
      `sha256:0695ae87…3662f8` (binary `c61ac47f…86adb5`).
    - Restart `unless-stopped`, 1 GB / 2 CPU cap, no published ports, Docker network `ark-helpers`.
    - Home node "The Ark helpers" `af5df6bd-025c-43f5-9a0d-4f6265d1da7c`, enrolled with `POST /certificates/clients`.
    - It is **not** in the fleet rollout policy, so Home never upgrades it. Upgrade it by hand (new digest) when the fleet
      moves, e.g. at the 8.1 move.
    - Folder `/mnt/cache/appdata/ark-helpers/relay/` (700): `config.yaml`, `home.env` (HOME_JWT, 600), `auth/` (node
      certificate), `plugins/`, `logs/`.
  - **Connecting:** CPA serves on `127.0.0.1:18317` inside its container (the node comes up on loopback even with
    `host: "0.0.0.0"` in config.yaml), so helpers join with `--network container:ark-helpers-relay` and use
    `ANTHROPIC_BASE_URL=http://127.0.0.1:18317` with key 13.
  - **Network:** outbound needs Home `:8327` and normal HTTPS to Anthropic/OpenAI.
  - **Neon:** not available there (no agy app).
  - **Tested:** 2026-12-23 15:17Z with key 13: Haiku 5.5, Sol 6.2 and Sonnet 5.6 via `/v1/messages`.
  - **Removal:** stop and remove the container, delete the node and key 13 in Home, then delete the folder.

## December 24: Home gets first claim on the Ark's CPU

- Relay bursts on 12-24 (00:54, 00:56, 03:10, 05:03 CT) were Home fencing nodes because its single SQLite writer missed
  the 3 s heartbeat save (`subscription heartbeat persistence expired; fencing lifetime`). They were not network drops.
  At 03:10 the cause was CPU: about 19 Hype helper starts (each `claude` start burns about 5–6 cores) on top of Plex
  transcodes pushed the load to 52 on 20 cores. Disk pressure alone did not do it: the mover and a 150 GB SMB media copy
  ran at 40% I/O pressure with Home normal. Some slow periods (01:25–01:59, 13:17–13:26) had an idle Ark, so at least
  one cause is still open.
- Chanse approved (2026-12-24): `cpu_shares: 10240` in `/mnt/cache/appdata/cpa-home/docker-compose.yml` (cgroup
  weight 639, default 100), applied live with `docker update` and no restart. Rollback: remove the line, then run
  `docker update --cpu-shares 1024 cpa-home`. Hype capped its helper container at 8 CPUs (weight 35) with a shared
  start gate (20 s apart).
- Read-only diagnostics on the Ark:
  - `fleet-jobs/slowsql-report.sh [since]` gives slow writes per hour from Home's log (normal is about 55–70 an hour).
  - `fleet-jobs/home-slow-sampler/` holds a 24 h per-minute sampler (stop it with the PID in `sampler.pid`).
- **Root cause of the 12-24 outages (11:40–18:41 CT):** the btrfs cache pool ran out of *unallocated* space, even with
  hundreds of GiB free inside existing chunks. From 12:05 the kernel logged `critical space allocation error, dev loop2` /
  error 28 on the Docker image (`/mnt/cache/system/docker/docker-xfs.img`, 150 GB, copy-on-write on btrfs). Docker then
  hung from 13:40 (`docker logs` blocked), so Home was unreachable while the Ark looked idle. At 17:42 XFS in the image
  hit corruption and shut down.
- Recovery was done by a Codex session Chanse opened on the MacBook at 17:22. It ran `btrfs balance -dusage=0` and
  `-musage=0` (with enospc errors), then `xfs_repair -L` (log zeroed; bad inodes removed; completed). It recreated cpa-home
  and ark-helpers-relay from their compose and config (Docker was back at 17:50), and moved CPA backups and recovery copies
  to `/mnt/disk17/cpa-home-repair/20261224-relocated/`. Home's database is bind-mounted, not in the image: it restarted
  cleanly, with no database errors. Some household apps lost configuration in the `-L` repair. Container logs from
  before 17:50 are gone.
- At 19:22 CT the pool still had only **22 GiB unallocated** (1841 of 1863 GiB allocated, 442 GiB free inside
  chunks). Hold big copies, rebuilds and the 8.1.18 upgrade until a light balance has reclaimed space.

## December 25: holiday Claude rotation and the order job's backup folder

- **Holiday rotation (Hype Orchestrator, decision 1639), until 2027-01-04 00:00Z:**
  - `fleet-jobs/holiday-spread/spread.py` runs every 5 minutes. Its cron file is
    `/boot/config/plugins/dynamix/holiday-spread.cron` (`2-59/5`), and it runs under `979.lock`.
  - It takes the 4 accounts with weekly room that refill soonest and rotates first place among them every 30 minutes.
    The reserve (chanse.arrington@gmail) stays at 2 and Microsoft at 1.
  - Fill-first sends everything to one account, and equal priorities don't spread: ties go to the lowest ID.
    Round-robin would spread requests but break prompt caching (about 99% cache hits), so it isn't used.
  - Every change is logged with before/after in `fleet-jobs/claude-order-changes.log`.
  - **Gmail Claude used last (decision 1735, Chanse 2026-12-29, page UEma1m52OR: no new Claude accounts; "But use it
    last.")**:
    - Live 14:52Z. The reserve-first exception (Dec 27–29) is removed, so `spread.py` keeps the Gmail reserve at 2,
      below every other Claude account; Microsoft stays at 1.
    - Its ceiling is 100% until 2027-01-10 00:00 CT (06:00Z). After that the normal rule applies: off at 45%, back on
      under 40%, fail closed. `reserve_cap.py` sets this with per-account `HOLIDAY_UNTIL`. Gmail Codex keeps its
      Jan 3 18:00 CT end.
    - Home routes fill-first with no session-sticky routing, so Gmail gets work only while every account above it is
      cooling down (weekly, five-hour or a short limit). Sessions leave it as soon as another account has room.
    - Backups: `*.bak-1735-20261229T145202Z`.
  - **First place moves every 60 minutes, not 30 (HYPE-19575, Orchestrator ruling 296464, live 2026-12-29 18:58:07Z):**
    `SLOT` 1800 → 3600 in `spread.py`, one line. Operations measured that a session landing on another account rewrites its
    whole prompt cache (about 334k tokens against 1.3k when it stays): 1,222 such requests were 40.5% of all Claude use
    in 12 hours. The switch minute was chosen so it caused no extra move. Undo: copy
    `spread.py.bak-19575-slot-20261229T185807Z` back. A fuller "stay until 80% of the five hours" rule and a Fable
    split are staged for review (`/tmp/sticky`, `/tmp/d19575j`); Home's built-in session stickiness
    (`routing.session-affinity`, off) adds a database write per request on the single SQLite writer, so it waits for a
    measured trial after Jan 10.
  - The decision-979 job is held for the whole rotation (`fleet-jobs/979-HOLD`), so the two jobs don't fight.
  - **At 2027-01-04 00:00Z** `spread.py` lifts `979-HOLD` itself (under `979.lock`, logged in
    `claude-order-changes.log`) and then does nothing. auto979 takes over and keeps the reserve last: it only reshuffles
    the numbers its eligible accounts already hold. Later tidy: delete the cron file, run `update_cron`, and clear the
    expired `979.json` holdouts.
- **Measured burn (cached Claude Code work):** about 220–330 requests per 1% of a Max 20x week, so one week is about
  22k–33k requests. Anthropic refused no requests for speed up to about 440 requests a minute. A full week shows up
  from Anthropic as `rate_limit_error` "would exceed your account's rate limit".
- **Fable:** Anthropic's `/api/oauth/usage` returns a separate `weekly_scoped` Fable window, which resets with the week.
  Home's quota reader stores only the 7-day window, so keeping Fable in Home needs a code change and a new build.
  - Reset grants come from `?cedar_ember=1&skip_spend=1`. Each account holds Fable grants (`launch-2610-fable`) but
    no weekly ones.
  - The grants say type "full" and `gives_back_weekly: true`. Whether pressing one gives back the whole week is
    unverified.
- **Order job backup folder:** since the 12-24 recovery, `data/backups` is a symlink to
  `/mnt/disk18/cpa-home-archives/backups`. auto979 refuses symlinked backup folders, so it couldn't write
  (`backup_directory_missing`).
  - Its `BACKUPS` now points at that real folder, keeping the Codex move. Backup of the old script:
    `auto979.py.bak-backupdir-*`.
  - The self-test's fake Home now answers the job's fleet-policy check. That check was added after the self-test was
    written, so the apply section had been failing.
  - All job sections pass. The last section still fails because it tests the one-time `install-shadow.py`, which is no
    longer in the folder.
- **Helpers' disk:** Hype's helpers get a fixed 40 GB image file on disk17 for `/work`, `/data`, `/spool` and
  `/mirror.git`, so they can't fill the cache pool again.
  - Done 12:30 CT: `/mnt/disk17/ark-helpers-vol/helpers.img` (XFS; the Ark's kernel has no ext4) is loop-mounted
    `nosuid,nodev` at `/mnt/cache/appdata/ark-helpers/vol`. The empty mount folder is `chattr +i`, so writes fail if it
    is ever unmounted.
  - User Scripts `ark-helpers-mount` (disks_mounted) and `ark-helpers-unmount` (stopping_svcs; waits up to 120 s, never
    forces) handle array start and stop. The helpers container keeps restart "no" and is started by hand only after the
    mount.
  - **Moved to disk11 on 12-26 (16:42–17:06 CT, Dev Tools, HYPE-16706):** disk17 also holds Duplicacy's photo backup
    storage, and the hourly check saturated it. The image is now `/mnt/disk11/ark-helpers-vol/helpers.img`, copied with
    `cp --sparse=never` so it stays fully allocated (root, mode 600, 40,000,000,000 B, `xfs_repair -n` clean).
    `src/ark-volume.sh` names it. Home, the relay and cache unallocated space were unchanged. Dev Tools deleted the
    disk17 copy on 2026-12-29 at 10:38Z, after a check that nothing used it. Home was normal before and after: all 7
    nodes healthy, no database errors or fences, and the usual rate of slow writes.
  - The new folder is not exported over SMB. The old folders stay as `*.pre-disk17` on the cache until a later tidy-up.
    `GitHub` and `brain` are still on the cache, uncapped.
  - Cache unallocated was unchanged by the move (29,999,808,512 B). Only a balance returns freed space.
  - The cache pool had 28 GiB unallocated at 10:53Z.
  - Reclaiming more takes a small filtered balance (`-dusage=10`, raised in steps). That's for Chanse's Codex session
    to run in a quiet window.
- **Claude status file for Operations (decision 1662):** `fleet-jobs/claude-status/status.json`.
  - About every 14 minutes the reserve-cap job's all-account sweep reads each Claude account's usage page
    (`EXTRA_EVERY_S` 780; it was 1800). It reads it once, with the reset option (`?cedar_ember=1`; never add
    `skip_spend=1`, which drops `extra_usage` and `spend`, the paid-overage fields Operations relies on), and
    `claude_status.write()` writes the file from that same read.
  - Per account it records weekly, Fable and five-hour percentages and reset times, the Fable share of the week, the
    reset grants and the number of resets held. It also records paid overage: `extra_usage_enabled`,
    `extra_usage_spent`, `extra_usage_currency` and `extra_usage_monthly_limit`.
  - Home's quota rows show no extra-usage window when overage is off with no limit or spend (`claudeExtraUsageWindow`).
    So "no row" there means off, not unknown.
  - Home's own 30-minute probe gets 429 on the Gmail reserve and chanse@hypesports, which the cap job reads every
    2 minutes. Home re-checks idle accounts only every 6 hours. Use the status file for current numbers.
  - It's read-only: no sign-ins and no Home writes.
  - It uses one reader per account because a second read of the same account within a couple of minutes gets a 429.
  - It's a separate step in the cap job: if writing the file fails, the cap still runs.
  - Operations' report-only SSH key (decision 1497) can print only `reserve-cap/status.json`, so that report also
    carries a copy of the file in `claude_status`. The report is rewritten every 2 minutes; the copy inside refreshes
    about every 14. The key is unchanged.
  - Backups of the cap job: `reserve_cap.py.bak-claudestatus-*` and `-claudestatus2-*`.
- **Codex pace reads for Operations (HYPE-17887, 2026-12-26):**
  - The cap job also reads OpenAI's usage page (`wham/usage`) for Hotmail, Developer and HypeSports once an hour
    (`CODEX_EVERY_S` 3600). It writes `codex_status` into reserve-cap/status.json with `plan_type` and, per window,
    `used_percent`, `limit_window_seconds`, `reset_after_seconds` and `reset_at`.
  - Gmail Codex reuses the cap's own 2-minute read; it gets no second read.
  - It's a separate step: if it fails, the cap still runs. Backup: `reserve_cap.py.bak-codexstatus-20261226T144558Z`.
  - A read uses no allowance and does not start the weekly timer. On fully unused Developer, two reads 3.5 minutes apart
    both showed `reset_after_seconds` 604800, and `reset_at` moved forward by the gap between them. A started window
    would have kept `reset_at` fixed.
- **Codex order (Chanse, 2026-12-27, decision 1697(6), page CUKZdNXzY1):** Chanse's Gmail Codex account is used
  **last**. It is now priority 0 (was 4); Hotmail 3, Developer 2 and HypeSports 1 are unchanged. Set 10:46:50 CT. The
  next minute's 21 Codex requests all went to Hotmail. The reserve cap still applies. This supersedes the 12-16 "Gmail
  Codex stays priority 4" choice. Backup: `reserve-cap/codex-priorities-before-20261227T164648Z.json`.
- **Paid-use guard (HYPE-19873, Hype Orchestrator via Operations, live 2026-12-29 06:56:55Z):**
  - `reserve-cap/paid_guard.py`, called by the cap job after its 13-minute sweep (inside a try: a guard failure never
    stops the cap). It covers every Claude account the cap job doesn't already cap. It reads only the claude-status file
    from that sweep, plus Home's quota snapshot for accounts it can't read, so it adds no usage-page reads.
  - Nobody may switch Claude paid use on without Chanse's yes. So a good reading of paid use ON switches the account off
    in Home at once. OFF keeps it in at any %: a full account is just refused, and the relay retries the same request on
    the next account within seconds (12-28: 14 refusals, all retried, no session saw an error).
  - Can't read (the usage page 429s near the limit), or the reading has no paid-use field:
    - last good reading ON: off;
    - last good reading OFF and under 6 h old: stays in;
    - last good reading older than 6 h: off if the newest known % (that reading or Home's quota, whichever is newer)
      is 98 or more;
    - never read: stays in, flagged.
    - Brake: with 3+ enabled Claude accounts unreadable at once, the 6-hour rule only reports.
    - A claude-status file older than 30 min counts as unreadable.
  - Floor: never fewer than 2 accounts switched on with room (newest % under 98). A switch-off that would break it is
    held with alert "floor". Exception: an ON reading at 98%+ goes out anyway, because it would start paying.
  - Returns only its own switch-offs, once a reading is OFF and under 95%. Never touches priorities or a person's
    switch-off.
  - Reports: the `paid_guard` block in `reserve-cap/status.json` (Ops' report key reads it), and `changes.jsonl` lines with
    `"rule": "paid_guard"`. State: `paid_guard_state.json`.
  - Self-tests: `python3 -I paid_guard.py --selftest` (cases A–T). Dry run: `python3 paid_guard.py --dry`.
  - Since decision 1735, it also applies rule 1 (paid use ON → off) to the two accounts the cap job owns (Gmail Claude,
    HypeSports). It never switches them back on.
  - Undo: restore `reserve_cap.py.bak-paidguard-20261229T065655Z`.
- **The Unraid scheduler balances the cache pool monthly:** `-dusage=50` on the 1st at 03:05
  (`/boot/config/plugins/dynamix/*.cron`). The next run is 2027-01-01 03:05 CT, under the live Home.

## January 2: sign-in wake for job-switched-off Claude accounts (#164)

- **Why:** Home stops refreshing a disabled account's sign-in, so about 8 h after the cap job or the paid-use guard
  switches a Claude account off, its usage page 429s for good and the job can never see it is safe to switch back on
  (decision 1768 lesson). Gmail Claude goes back under the 50% rule on 2027-01-10 00:00 CT.
- **Installed 2027-01-02 15:00:04Z** (Hype Operations' go, Orchestrator 320101) with
  `reserve-cap/stage-164/install_164.sh`. It checks the two live scripts' hashes and all self-tests, then backs up
  `reserve_cap.py`, `paid_guard.py` and `paid_guard_state.json` as `*.bak-164-20270102T150004Z`.
- **`reserve-cap/signin_wake.py`** runs every cap round after the paid-use guard, inside its own try. It only wakes a
  Claude account that the job itself switched off (never a person's switch-off, never Microsoft), whose last paid-use
  reading is a plain OFF with nothing spent, and whose sign-in expires within 2 h (or already has). A wake is: switch it
  on, `POST /credentials/refresh {"auth_index": id}`, then switch it off again (3 tries; a failure shows as
  `signin_wake.error`). A failed refresh backs off 1 h. It logs to `changes.jsonl` with `"rule": "signin_wake"`, state
  in `wake_state.json`, and a `signin_wake` block in `status.json`. Alerts: `wake_failed`, `no_expiry`,
  `no_paid_use_reading`; `backing_off` shows as an account's reason. It reads only the `expired` field of a sign-in.
- **`paid_guard.py`** now stores the paid-use reading for the two accounts the cap job owns too (Gmail Claude,
  HypeSports), so the wake has a reading for them. The first was on record at 15:10:04Z (Gmail: OFF, spent 0).
- **`reserve_cap.py`:** if Gmail Claude's usage page can't be read, it stays in for up to 20 minutes when its last good
  reading was under 40%, instead of being switched off after two failures. Everything else still fails closed.
- The staged Saturday snapshot seed (`seed_164.py`) was not needed: installing early meant the guard records Gmail's
  reading itself. The install printed "no seed: no good snapshot", as expected.
- Accepted: five clean cap rounds, no new lines in `errors.log`, no new actions in `changes.jsonl`, `signin_wake` with no
  alerts and no error.
- **Undo:** `bash reserve-cap/stage-164/undo_164.sh` (takes the cap lock, restores both scripts from the `.bak-164-*`
  copies, removes `signin_wake.py` and any seeded entry, reruns the self-tests).
- Also on 2027-01-02 04:10Z (Orchestrator's yes): Moxy's and Chip's OpenClaw fallbacks, which named a model the relays
  no longer serve, are now `["cpa-gui/gpt-6.2-sol", "cpa-gui/claude-opus-5-6"]` (backups
  `openclaw.json.bak-fallbacks-20270102T041014Z` / `…T041108Z`).
