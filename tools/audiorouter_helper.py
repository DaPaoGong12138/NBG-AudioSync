#!/usr/bin/env python
"""AudioLink audio helper.

Commands:
  list
  set-volume --pids 1,2 --volume 0-100 [--muted 0|1]
  route --pids 1,2 --device <endpoint-id>
  clear --pids 1,2

All commands print one JSON object on stdout. Diagnostics go to stderr.
"""
import argparse
import json
import os
import subprocess
import sys

sys.stdout.reconfigure(encoding="utf-8")


def render_devices():
    from pycaw.pycaw import AudioUtilities

    default = AudioUtilities.GetSpeakers()
    default_id = getattr(default, "id", "") or ""
    out = []
    for dev in AudioUtilities.GetAllDevices():
        state = getattr(getattr(dev, "state", None), "name", "")
        if state != "Active":
            continue
        did = str(getattr(dev, "id", "") or "")
        if not did.startswith("{0.0.0"):
            continue
        out.append({
            "id": did,
            "name": getattr(dev, "FriendlyName", "") or did,
            "isDefault": did == default_id,
        })
    out.sort(key=lambda d: (not d["isDefault"], d["name"].lower()))
    return out, default_id


def cmd_list(_args):
    devs, default_id = render_devices()
    print(json.dumps({"ok": True, "devices": devs, "defaultId": default_id},
                     ensure_ascii=False))


def device_sessions(dev):
    from pycaw.utils import AudioSession
    from pycaw.api.audiopolicy import IAudioSessionControl2

    mgr = dev.AudioSessionManager
    enum = mgr.GetSessionEnumerator()
    count = enum.GetCount()
    sessions = []
    for i in range(count):
        ctl = enum.GetSession(i)
        if ctl is None:
            continue
        ctl2 = ctl.QueryInterface(IAudioSessionControl2)
        if ctl2 is not None:
            sessions.append(AudioSession(ctl2))
    return sessions


def cmd_set_volume(args):
    from pycaw.pycaw import AudioUtilities

    pids = set(args.pids)
    level = max(0, min(100, int(args.volume))) / 100.0
    found = set()
    errors = []
    for dev in AudioUtilities.GetAllDevices():
        state = getattr(getattr(dev, "state", None), "name", "")
        if state != "Active":
            continue
        if not str(getattr(dev, "id", "")).startswith("{0.0.0"):
            continue
        try:
            sessions = device_sessions(dev)
        except Exception as exc:  # noqa: BLE001
            errors.append(str(exc))
            continue
        for sess in sessions:
            try:
                pid = int(sess.ProcessId)
            except Exception:  # noqa: BLE001
                continue
            if pid not in pids:
                continue
            try:
                sess.SimpleAudioVolume.SetMasterVolume(level, None)
                sess.SimpleAudioVolume.SetMute(bool(args.muted), None)
                found.add(pid)
            except Exception as exc:  # noqa: BLE001
                errors.append(f"pid {pid}: {exc}")
    result = {
        "ok": True,
        "applied": sorted(found),
        "missing": sorted(pids - found),
        "errors": errors,
    }
    print(json.dumps(result, ensure_ascii=False))


def router_exe():
    candidate = os.path.join(os.path.dirname(sys.executable), "winappaudiorouter.exe")
    if os.path.exists(candidate):
        return candidate
    return "winappaudiorouter"


def run_router(pids, extra):
    exe = router_exe()
    results = {}
    all_ok = True
    for pid in pids:
        cmd = [exe] + extra + ["--pid", str(pid)]
        try:
            proc = subprocess.run(cmd, capture_output=True, text=True,
                                  encoding="utf-8", errors="replace", timeout=15)
            ok = proc.returncode == 0
            results[str(pid)] = {
                "ok": ok,
                "message": (proc.stdout or proc.stderr or "").strip()[:500],
            }
            all_ok = all_ok and ok
        except Exception as exc:  # noqa: BLE001
            results[str(pid)] = {"ok": False, "message": str(exc)}
            all_ok = False
    print(json.dumps({"ok": all_ok, "results": results}, ensure_ascii=False))


def cmd_route(args):
    run_router(args.pids, ["route", "--device", args.device])


def cmd_clear(args):
    run_router(args.pids, ["clear"])


def main():
    parser = argparse.ArgumentParser()
    sub = parser.add_subparsers(dest="command", required=True)

    sub.add_parser("list")

    p_vol = sub.add_parser("set-volume")
    p_vol.add_argument("--pids", required=True, type=lambda s: [int(x) for x in s.split(",") if x.strip()])
    p_vol.add_argument("--volume", required=True, type=int)
    p_vol.add_argument("--muted", type=int, default=0)

    p_route = sub.add_parser("route")
    p_route.add_argument("--pids", required=True, type=lambda s: [int(x) for x in s.split(",") if x.strip()])
    p_route.add_argument("--device", required=True)

    p_clear = sub.add_parser("clear")
    p_clear.add_argument("--pids", required=True, type=lambda s: [int(x) for x in s.split(",") if x.strip()])

    args = parser.parse_args()
    try:
        if args.command == "list":
            cmd_list(args)
        elif args.command == "set-volume":
            cmd_set_volume(args)
        elif args.command == "route":
            cmd_route(args)
        elif args.command == "clear":
            cmd_clear(args)
    except Exception as exc:  # noqa: BLE001
        print(json.dumps({"ok": False, "error": str(exc)}, ensure_ascii=False))
        sys.exit(1)


if __name__ == "__main__":
    main()
