# CPA Home node-local fleet executor

Home owns the maintenance policy, timing, verified releases, canary/serial rollout, rollback and
results. This package executes only the current node's typed tasks using its existing verified
mTLS certificate. It stores no Management secret and requires no SSH coordinator on Home or a laptop.

On a node, from this directory:

```sh
python3 -B install.py --host home.example --agent moxy
```

The agent name selects the node-local agent-os maintenance lock (`moxy`, `hyper`, `lara`, `chip`).
For a standalone CPA node without an agent-os maintenance lock, omit `--agent`. Certificate
files remain owned by CPA in `~/.cli-proxy-api/`; the worker verifies Home's CA and hostname.

On macOS arm64, the installer adds the existing `ai.openclaw.cpa-home-fleet-worker` launchd job.
On Linux arm64 or amd64, run the same installer as the CPA service owner, not as root. It copies
`cpa-home-fleet-worker.service` and `.timer` into the user's systemd configuration and enables
only the timer. The user manager must already be running; enable linger separately if the worker
must poll after logout. Before installing, verify `systemctl --user is-active cpa-home-node.service`
reports `active`. The installer does not create or restart the CPA node service.

The Linux node must run `~/.openclaw/services/cpa-home-node/cli-proxy-api`, with its existing
`install-manifest.json`, a native API on `127.0.0.1:18317`, and readiness on
`http://127.0.0.1:18319/healthz`. A readiness wrapper reports `ready`, `supervisor_pid` and
`cpa_pid`; the worker ties the supervisor to systemd and checks the actual CPA executable's hash.
Use the same local probe key setup as on macOS. If OpenClaw is installed outside the systemd user
manager's `PATH`, set `PATH` in a `cpa-home-fleet-worker.service` user drop-in to include the
OpenClaw and Node executable directories as well as `/usr/bin`. View worker status with
`systemctl --user status cpa-home-fleet-worker.timer` or logs with
`journalctl --user -u cpa-home-fleet-worker.service`.

Workers poll about once a minute. Home sends at most one typed task with an exact lease token.
The local run lock, maintenance lock, retained receipts and server lease prevent duplicate work.
A certificate can read/report only its own registered node tasks. Model sync preserves operator
choices and unrelated configuration. Updates restart the existing node service in place and
can restore the verified `.bak`; they never disable or unload the node unit.

Catalog tasks update OpenClaw and Claude Code independently. A CPA-wired Claude Code
installation is a catalog target even without OpenClaw, so laptop menus participate in
Home's normal schedule. Claude Code receives the latest native Fable, Opus, Sonnet and
Haiku models from its own key-scoped CPA listing. Encoded provider aliases are excluded.
The generated entries appear before existing custom picker options; defaults and sessions
are never changed. Older built-in choices remain controlled by Claude Code itself.

Only rows that still exactly match the worker's ownership record are replaced on a future
model release. Edited/generated rows become user-owned. Ownership and two retained private
configuration backups live in the existing worker state directory. Writes detect concurrent
edits; an ownership-publication failure rolls back only the affected picker field.

Settings, bundle hashes and private receipts live under
`~/.openclaw/services/cpa-home-fleet-worker/` and `~/.openclaw/state/cpa-home-fleet-worker/`.
The worker prints status codes, operation and job ID, never lease tokens or credentials. Home's
Management API `GET /v8/management/fleet` shows the fleet-wide policy and history.

To pause future polls on this executor only (let any active task finish):

```sh
# macOS
launchctl bootout gui/$(id -u)/ai.openclaw.cpa-home-fleet-worker
# Linux
systemctl --user stop cpa-home-fleet-worker.timer
```

On Linux, resume with `systemctl --user start cpa-home-fleet-worker.timer`.

Pause Home policy before manual fleet maintenance. If Home reports an active task, let its owner
finish/reconcile before changing ownership. Keep receipts and binary/config backups; do not reset
whole configurations or restore old OAuth state. The older MacBook fleet coordinator is retired.

### Downgrading Home to an image without Linux fleet support

The older image rejects Linux inventory and may drop Linux assets when it rewrites fleet state.
A Linux task left active would block other workers. Before switching the Home image:

1. Save the current fleet policy. Before pausing it, make sure there is no rollout, or its phase
   is `complete` or `held`. For an in-progress upgrade, including a gap between tasks, call
   `POST /v8/management/fleet/releases/:version/hold` and confirm phase `held`, or let the rollout
   complete. A rollback cannot enter `held`; finish or reconcile it on the Linux-capable image
   and resolve the rollout before continuing. Wait for any active task to finish or reconcile;
   the policy API refuses changes while one is active.
2. Pause the fleet policy (`enabled: false`).
3. Remove all Linux entries from the policy's `nodes` list in a separate update. Do not revoke
   their CPA certificates or stop the node services.
4. Read `GET /v8/management/fleet` again. Confirm the rollout phase is safe, the policy is
   disabled, no Linux node is in policy, and no task or task lease remains (`active` is absent).
   Only then switch images.

After rolling forward, restore Linux membership with the policy still paused and let the workers
report their platforms. Wait for a release check and verify the matching `latest.platform_assets`
before re-enabling upkeep. Release checks repopulate `latest`; they never repair an old rollout's
pinned payload. If a held rollout lost a required Linux asset, keep it held and review a different
verified target instead of trying to resume it.

After an enabled Home plan is received, normal polling prunes only top-level release archives
and completed task receipts. It keeps the two most recently downloaded archives (file modification
time), plus installed, manifest rollback, Home-accepted and current task before/target versions.
Rollback still uses the verified service-root `.bak` binary; those backups are never pruned here.
Success, failure and blocked receipts are retained for seven days for diagnosis and report retries.
Home's current task is always kept, even after its lease expires, so retrying a report cannot
repeat execution. Running, unknown or unreadable receipts stay. Cleanup is skipped while Home
is unavailable or disabled, because a disabled plan does not disclose its active task.

Cleanup has a one-second cooperative work budget and removes at most 100 files per poll; backlog
is drained across polls. An incomplete directory scan deletes nothing, rather than guessing the
newest archives. File operations can exceed that budget on a stalled filesystem. Only regular
files with exact version-archive or UUID-receipt names qualify; no directories or symlinks are
followed. Settings, locks, acceptance/latest records, staged binaries, catalog backups and old
workstream folders are untouched. Cleanup failures log fixed codes and do not prevent tasks.

Offline worker tests from this directory: `python3 -IB -m unittest discover -p 'test_*.py'`.
With Python 3.11 or newer, `python3 -IB -m unittest discover -p '*test*.py'` also runs the
historical deployment and backup-tool checks.
Home's Go state-machine and security tests run on the Ark with the rest of the Home suite.
