# ws-0063 — Hyper's RTX joins as the sixth CPA Home node (first Linux node)

Status: the node has been live and verified since 2026-12-03 08:31 UTC. Claude Code and Codex on the RTX go through it.
Home 464f43a (Linux fleet support) was deployed at 07:30 CT the same day. The RTX is now a **required** fleet node,
and its upgrade worker is installed.

## Chanse's decisions (2026-12-03)

- Access: a **new key** with the same shared pool as the minis (channel group 1 only: shared
  Claude, Codex, Antigravity, xAI). No Copilot, no private Microsoft fallback.
- Copilot plugin: "let it skip". Not possible — see below; an ARM build was added instead.
- Wire **Claude Code and Codex** on the RTX to the node.
- Upgrades: **teach Home Linux now** (separate PR, separate announced Home deploy).
- Later decisions, on review page B5Hnsfc90k:
  - Deploy as soon as ready, with about 15 minutes' notice to the Hype Orchestrator.
  - The RTX is **required**, like the minis.
  - **No rotation** of the six device keys. A masked lookup printed them in full into the working session only; they never left it.

## The machine

`hyper@hypers-rtx`, Tailscale `100.93.222.50`, Omarchy (Arch) Linux, kernel 7.3.6,
**aarch64** (NVIDIA RTX Spark N1X), 20 cores, 120 GiB RAM, systemd user manager with
`Linger=yes` (user services run at boot without a login). No passwordless sudo, no `lsof`.

## What was set up

| Item | Value |
| --- | --- |
| Home client key | id **12**, "Agent OS — Hyper’s RTX", user 5 (Hyper), channels `[1]`, model groups `[]` |
| Home node | `695d7cc4-3138-4c50-94e7-e07c71782bad`, name `Hyper’s RTX` |
| CPA core | 8.0.80 `linux_aarch64`; archive sha256 `c016b923…fe82ec5a` matched `checksums.txt` and GitHub's asset digest; binary sha256 `94fedf76…b851f011` |
| Service root | `~/.openclaw/services/cpa-home-node/` (0700): `cli-proxy-api`, `hyper-shadow.mjs`, `shadow-readiness.mjs`, `home-runtime.yaml` (= agent-os `pilot-config.json`), `enrollment.json`, `install-manifest.json` |
| Service | `~/.config/systemd/user/cpa-home-node.service`, `Restart=always`, enabled for `default.target`; logs in journald (`journalctl --user -u cpa-home-node`) |
| Ports | 127.0.0.1:18317 CPA, 127.0.0.1:18319 wrapper `/healthz` |
| Node certificate | `~/.cli-proxy-api/` (fetched by CPA from `HOME_JWT`, files 0600) |

Home numbered the key 12 because ids 7–11 were used by earlier, now-deleted keys.

### Linux-specific changes

- **Readiness port check.** The wrapper checked port ownership with `/usr/sbin/lsof`. On Linux
  it now uses `/usr/bin/ss -Hltnp 'sport = :PORT'` and reads `pid=N`, failing closed when a row
  hides its owner (another user's socket) or no listener covers `127.0.0.1` (the probe address).
  agent-os PR #878, merged `f6ff9d87` after two review rounds; tests 14/14 on the RTX. The
  deployed file equals the merged one (sha256 `0cf141e2…`).
- **Copilot plugin for linux/arm64.** CPA **exits at startup** when Home's plugin manifest has no
  artifact for its platform (`ERR plugin cliproxyapi-copilot: artifact not found for linux/arm64`),
  so "let it skip" is not possible on CPA 8.0.80. v0.3.7 was built natively on the RTX
  (`golang:1.26-bookworm`, arm64; `go test ./...` passed), uploaded as an extra asset to the
  existing v0.3.7 release (`cliproxyapi-copilot_0.3.7_linux_arm64.zip`, 12,475,618 bytes, sha256
  `5e6e680c…e57487`; the downloaded copy re-verified), and added as a third entry to
  `plugins.configs.cliproxyapi-copilot.store.install.artifacts` (PUT on that path only; the
  linux/amd64 and darwin/arm64 entries are byte-identical). All five existing nodes stayed
  healthy with `reported_ok`. Future releases build it in CI: plugin fork PR #4, merged
  `cdc8d53` (`build-linux-arm64` on `ubuntu-24.04-arm` in both PR checks and releases). Any plugin
  added to Home later must also ship a linux/arm64 artifact, or the RTX node will not start.

## Claude Code and Codex on the RTX

- Omarchy runs `claude` through `omarchy-agent-account-exec`; with no extra account selected it
  uses the default `~/.claude` and `~/.codex`, so those files are the ones wired.
- `~/.config/cpa-home/client-key` (0600) holds key 12; `~/.claude/bin/cpa-home-key.sh` (0700)
  prints it. No 1Password fallback on this machine.
- `~/.claude/settings.json`: `apiKeyHelper`, `env.ANTHROPIC_BASE_URL=http://127.0.0.1:18317`,
  `env.CLAUDE_CODE_API_KEY_HELPER_TTL_MS=86400000`, and `modelPicker` copied from the MacBook.
  Backup: `~/.claude/backups/settings.json.pre-cpa-home-20261203T083752Z`.
- `~/.codex/config.toml` (new): provider `cpa` → `http://127.0.0.1:18317/v1`, `responses` wire
  API, auth command = the same key script, model `gpt-6.2-sol`, high reasoning.
- Codex CLI 0.173.0 was installed by Chanse with `omarchy install ai cli codex` (sudo). Its first
  run added Omarchy's `[features] hooks`, `[tui]` and a trusted hook hash to `config.toml`; the
  `cpa` provider settings are unchanged.

## Verification (2026-12-03 UTC)

- `/healthz` ready; Home `/nodes`: all six nodes healthy, all `reported_ok`; the RTX reports
  Copilot 0.3.7 `loaded` from `plugins/linux/arm64/cliproxyapi-copilot-v0.3.7.so`, platform
  linux/arm64.
- `/v1/models` with key 12: 55 models (same catalog as the minis), no `copilot/` models.
- Real requests, all recorded in Home under key 12 and served by shared accounts:
  usage 5541727 (Sonnet 5.5, curl), 5541728 (GPT 6.2 Sol, curl), 5541777 (Sonnet 5.5,
  `claude -p`), 5541781 (Opus 5.5, `claude -p`), 5541791 (GPT 6.2 Sol, Responses API — the
  path Codex uses), 5552793 (GPT 6.2 Sol, real `codex exec`, 09:58 UTC).

## Upgrades

Home's `/fleet` automation only knew darwin/arm64 (release asset name hard-coded, launchd-only
worker). PR #60 (`feat/fleet-linux-nodes`) adds per-platform release assets (darwin_aarch64,
linux_aarch64, linux_amd64, each checksum-verified; a node never gets another platform's binary,
and a rollout holds if a required node's asset is missing) and a systemd worker
(`cpa-home-fleet-worker.timer`, 60 s) whose upgrade/rollback verifies the running CPA child's
`/proc/<pid>/exe` hash. Mac workers and payloads are unchanged.

Before the deploy, the systemd upgrade path was rehearsed for real on the RTX:
1. 8.0.79 → 8.0.80: UPGRADED in 5 s.
2. Forced rollback: ROLLED_BACK in 13 s.
3. Upgrade again: UPGRADED in 8 s.
4. Rerun: ALREADY_CURRENT.

`cli-proxy-api.8.0.79.bak` stays as the rollback copy.

### Home deploy (2026-12-03)

- Image `cpa-home:1.1.10-claude-fleet-464f43a` (`sha256:f3de5454…`). Panel files were mirrored from the live
  instance. The swap ran detached on the Ark (`cpa-home-build/ws0063/driver.sh`), with an automatic rollback to 97804d6.
- Order of steps:
  1. 979 hold.
  2. Fleet policy paused.
  3. Swap at 13:30:01Z: Home stopped and the new image started. At 13:30:07Z the migration had completed, the API answered, and 5 nodes were healthy.
  4. All 6 nodes healthy, panel 200, no error lines.
  5. Real Sonnet 5.5 and GPT 6.2 Sol requests through both the MacBook and RTX nodes.
- The first attempt, planned for 04:30 CT, never fired. The wait timer parsed `…Z` with macOS
  `date -j` as local time. Home was untouched, and the Hype Orchestrator moved the slot to 07:30 CT.
- Then:
  - Policy restored, with `rtx` added as `required: true`.
  - Worker installed with `install.py --host 100.110.133.6` (bundle `e6879f04b9fe5feb`).
  - First runs: `disabled` while paused, then a catalog job `success`.
  - Home `/fleet` shows the RTX as `linux/arm64`, 8.0.80, binary sha `94fedf76…`, catalog synced.
  - Claude Code on the RTX still answered afterwards.
  - 979 hold released.
- The worker touches only `~/.openclaw/services/cpa-home-node` and `~/.claude/settings.json`'s model menu.
  It never touches Docker, Node, pnpm, the Supabase CLI, system packages or `~/hype-ci-work`. This was agreed with the Hype Orchestrator.
  CPA upgrades happen only in Home's announced 02:00 CT windows.

## Rollback

- On the RTX: `systemctl --user disable --now cpa-home-node`; move (do not delete)
  `~/.openclaw/services/cpa-home-node`, `~/.cli-proxy-api` and the unit file aside; restore the
  Claude settings backup; delete `~/.codex/config.toml` and `~/.claude/bin/cpa-home-key.sh`.
- In Home: remove `rtx` from fleet policy `nodes` first; `systemctl --user disable --now cpa-home-fleet-worker.timer`; `DELETE /api-keys` for id 12; remove the linux/arm64 entry from the plugin artifacts
  list (only after the RTX node is stopped). The node record has no tested revoke path (same as
  the MacBook).

## Not done / follow-ups

- Key 12 is not in 1Password: `op` on the laptop could not see the SKYNET vault in this session.
  Home holds the key; add a `CPA Home access — Hyper’s RTX` item when `op` works.
- No OpenClaw agent or gateway on the RTX; it is a node plus Claude Code/Codex only.
