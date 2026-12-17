#!/usr/bin/env python3
"""Reserve cap (Chanse via Hype Orchestrator, 2026-12-16): keep the fleet under a usage cap on
Chanse's personal-Gmail Claude and Codex accounts. Reads each account's live usage from the
provider through Home's /requests/api-call (works while the account is paused), then pauses or
resumes it with PATCH /credentials/status. Writes nothing else. Never resumes a pause it did not make.
"""
import datetime as dt
import fcntl
import json
import os
import sys
import tempfile
import urllib.error
import urllib.request
from pathlib import Path

HOME = "http://100.110.133.6:8327/v8/management"
ENV = Path("/mnt/cache/appdata/cpa-home/.env")
JOB = Path("/mnt/cache/appdata/cpa-home/fleet-jobs/reserve-cap")
STATE, STATUS, LOG = JOB / "state.json", JOB / "status.json", JOB / "changes.jsonl"
FAILS_BEFORE_PAUSE = 3  # consecutive unreadable checks (~6 min) before failing closed
BODIES = {}
EXTRA_EVERY_S = 1800  # paid extra-usage switch, every Claude account (Operations, HYPE-14367); slow to avoid 429s

ACCOUNTS = [
    # cap = Chanse's limit; pause at cap-5 so a 2-minute check interval cannot overshoot; resume 5 below that.
    {"id": "d95b7988-e30a-446b-8b8b-61dabed87d2e", "provider": "claude", "cap": 50, "pause_at": 45, "resume_below": 40},
    {"id": "385a81d7-7477-4384-b54d-f92d0b7644c3", "provider": "codex", "cap": 75, "pause_at": 70, "resume_below": 65},
    # chanse@hypesports.live has paid extra usage ON ($40/month): stop at 98% of any window so the fleet never
    # spends past the plan without Chanse's yes (Hype Orchestrator via Operations, 2026-12-16).
    {"id": "24e5779d-cd29-4f9f-89c7-45a577e9d70e", "provider": "claude", "cap": 100, "pause_at": 98, "resume_below": 95},
]
READS = {
    "claude": {"url": "https://api.anthropic.com/api/oauth/usage",
               "header": {"Authorization": "Bearer $TOKEN$", "anthropic-beta": "oauth-2025-04-20"}},
    "codex": {"url": "https://chatgpt.com/backend-api/wham/usage",
              "header": {"Authorization": "Bearer $TOKEN$", "User-Agent": "codex_cli_rs/0.177.0"}},
}


def now_iso():
    return dt.datetime.now(dt.timezone.utc).replace(microsecond=0).isoformat().replace("+00:00", "Z")


def password():
    for line in ENV.read_text().splitlines():
        if line.startswith("MANAGEMENT_PASSWORD="):
            value = line.split("=", 1)[1].strip().strip("'\"")
            if value:
                return value
    raise SystemExit("management_password_missing")


def call(secret, method, path, body=None):
    req = urllib.request.Request(HOME + path, method=method,
                                 data=None if body is None else json.dumps(body).encode(),
                                 headers={"Authorization": "Bearer " + secret, "Content-Type": "application/json"})
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    with opener.open(req, timeout=20) as resp:
        return json.load(resp)


def windows_claude(b):
    out = {}
    for key in ("five_hour", "seven_day", "seven_day_opus", "seven_day_sonnet"):
        if isinstance(b.get(key), dict) and b[key].get("utilization") is not None:
            out[key] = float(b[key]["utilization"])
    for lim in b.get("limits") or []:  # includes per-model weekly limits (e.g. Fable)
        pct = lim.get("percent_precise", lim.get("percent"))
        if pct is not None:
            out[lim.get("kind", "limit") + (":" + lim["scope_key"] if lim.get("scope_key") else "")] = float(pct)
    return out


def windows_codex(b):
    rl, out = b.get("rate_limit") or {}, {}
    for key in ("primary_window", "secondary_window"):
        if isinstance(rl.get(key), dict) and rl[key].get("used_percent") is not None:
            out[key] = float(rl[key]["used_percent"])
    for i, extra in enumerate(b.get("additional_rate_limits") or []):
        for key in ("primary_window", "secondary_window"):
            w = (extra.get("rate_limit") or {}).get(key) or {}
            if w.get("used_percent") is not None:
                out["additional%d_%s" % (i, key)] = float(w["used_percent"])
    if rl.get("limit_reached") or rl.get("allowed") is False:
        out["limit_reached"] = 100.0
    return out


def read_usage(secret, acct):
    r = READS[acct["provider"]]
    d = call(secret, "POST", "/requests/api-call",
             {"auth_index": acct["id"], "method": "GET", "url": r["url"], "header": r["header"]})
    code = d.get("status_code") or d.get("status")
    if code != 200:
        raise ValueError("provider_http_%s" % code)
    body = d.get("body")
    body = json.loads(body) if isinstance(body, str) else body
    BODIES[acct["id"]] = body  # reused by the extra-usage sweep: a second read seconds later gets a 429
    w = (windows_claude if acct["provider"] == "claude" else windows_codex)(body)
    if not w:
        raise ValueError("no_windows")
    return w


def extra_usage_fields(body):
    e = body.get("extra_usage") or {}
    return {k: e.get(k) for k in ("is_enabled", "credits_can_pay", "monthly_limit", "used_credits", "currency",
                                  "disabled_reason", "spend_limit_reached")}


def sweep_extra_usage(secret, creds, state):
    """Home keeps a 'claude-extra-usage' window even when it is off, so read Anthropic's switch directly."""
    cache = state.get("extra_usage") or {}
    last = cache.get("checked_at")
    if last and (dt.datetime.now(dt.timezone.utc) - dt.datetime.fromisoformat(last.replace("Z", "+00:00"))).total_seconds() < EXTRA_EVERY_S:
        return cache
    out = {}
    for cid, cred in creds.items():
        if cred.get("provider") != "claude":
            continue
        row = {"email_label": cred.get("label"), "home_disabled": bool(cred.get("disabled"))}
        if cid in BODIES:
            row.update(extra_usage_fields(BODIES[cid]), read_error=None)
            out[cid] = row
            continue
        try:
            d = call(secret, "POST", "/requests/api-call", {"auth_index": cid, "method": "GET",
                     "url": READS["claude"]["url"], "header": READS["claude"]["header"]})
            code = d.get("status_code") or d.get("status")
            if code != 200:
                raise ValueError("provider_http_%s" % code)
            body = d.get("body")
            row.update(extra_usage_fields(json.loads(body) if isinstance(body, str) else body), read_error=None)
        except (urllib.error.URLError, OSError, ValueError, KeyError, TypeError, AttributeError) as e:
            row["read_error"] = type(e).__name__ + ":" + str(e)[:80]
        out[cid] = row
    cache = {"checked_at": now_iso(), "accounts": out}
    state["extra_usage"] = cache
    return cache


def decide(enabled, owned, used, fails, a):
    """Return (action, owned). used=None means unreadable this round; fails counts this round."""
    if used is None:
        if enabled and fails >= FAILS_BEFORE_PAUSE:
            return "pause", True
        return None, owned
    if used >= a["pause_at"]:
        return ("pause", True) if enabled else (None, owned)
    if not enabled and owned and used < a["resume_below"]:
        return "resume", False
    return None, owned if not enabled else False


def selftest():
    a = {"pause_at": 45, "resume_below": 40}
    assert decide(True, False, 44.9, 0, a) == (None, False)
    assert decide(True, False, 45, 0, a) == ("pause", True)
    assert decide(False, True, 42, 0, a) == (None, True)          # hysteresis: stay paused
    assert decide(False, True, 39, 0, a) == ("resume", False)
    assert decide(False, False, 0, 0, a) == (None, False)         # a human's pause is never lifted
    assert decide(True, False, None, 2, a) == (None, False)
    assert decide(True, False, None, 3, a) == ("pause", True)      # fail closed
    assert decide(False, True, None, 9, a) == (None, True)
    assert windows_codex({"rate_limit": {"limit_reached": True, "primary_window": {"used_percent": 12}}})["limit_reached"] == 100
    assert max(windows_claude({"five_hour": {"utilization": 3}, "limits": [
        {"kind": "weekly_scoped", "scope_key": "fable", "percent": 7, "percent_precise": 6.6}]}).values()) == 6.6
    assert extra_usage_fields({"extra_usage": {"is_enabled": True, "credits_can_pay": "yes", "monthly_limit": 4000}})[
        "is_enabled"] is True
    assert extra_usage_fields({})["is_enabled"] is None
    print("selftest ok")


def atomic_write(path, data):
    fd, tmp = tempfile.mkstemp(dir=str(JOB), prefix=".tmp-")
    with os.fdopen(fd, "w") as f:
        json.dump(data, f, indent=1, sort_keys=True)
        f.write("\n")
    os.chmod(tmp, 0o644)
    os.replace(tmp, path)


def main(dry):
    JOB.mkdir(exist_ok=True)
    lock = open(JOB / ".lock", "w")
    fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    secret = password()
    state = json.loads(STATE.read_text()) if STATE.exists() else {}
    creds = {f["id"]: f for f in call(secret, "GET", "/credentials")["files"]}
    status = {"updated_at": now_iso(), "dry_run": dry, "accounts": []}
    for a in ACCOUNTS:
        st = state.setdefault(a["id"], {"owned_pause": False, "fails": 0})
        cred = creds.get(a["id"])
        if cred is None:
            raise SystemExit("credential_missing")
        enabled = not cred.get("disabled")
        try:
            w, err = read_usage(secret, a), None
            st["fails"] = 0
        except (urllib.error.URLError, OSError, ValueError, KeyError, TypeError) as e:
            w, err = None, type(e).__name__ + ":" + str(e)[:80]
            st["fails"] += 1
        used = max(w.values()) if w else None
        action, owned = decide(enabled, st["owned_pause"], used, st["fails"], a)
        if action and not dry:
            r = call(secret, "PATCH", "/credentials/status", {"name": a["id"], "disabled": action == "pause"})
            if r.get("status") != "ok":
                raise SystemExit("patch_not_ok")
            enabled = action == "resume"
            with open(LOG, "a") as f:
                f.write(json.dumps({"at": now_iso(), "id": a["id"], "provider": a["provider"],
                                    "action": action, "used_max": used, "windows": w, "error": err}) + "\n")
        if not dry:
            st["owned_pause"] = owned
        if action and not dry:
            st["last_change"] = {"at": now_iso(), "action": action, "used_max": used}
        state_word = ("allowed" if enabled else
                      "paused_by_cap" if (owned if not dry else st["owned_pause"]) else "paused_by_human")
        status["accounts"].append({"id": a["id"], "provider": a["provider"], "email_label": cred.get("label"),
                                   "cap_percent": a["cap"], "pause_at_percent": a["pause_at"],
                                   "resume_below_percent": a["resume_below"], "used_max_percent": used,
                                   "windows": w, "read_error": err, "consecutive_read_failures": st["fails"],
                                   "state": state_word, "would_do" if dry else "did": action,
                                   "last_change": st.get("last_change")})
    status["claude_extra_usage"] = sweep_extra_usage(secret, creds, state if not dry else dict(state))
    if not dry:
        atomic_write(STATE, state)
    atomic_write(STATUS if not dry else JOB / "status.dry.json", status)
    print(json.dumps(status, indent=1))


if __name__ == "__main__":
    if "--selftest" in sys.argv:
        selftest()
    else:
        main("--apply" not in sys.argv)
