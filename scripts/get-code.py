#!/usr/bin/env python3
"""get-code.py - quickly capture a fresh QQ classic farm login code on Windows.

How the code is obtained:
  QQNT runs the farm as a miniapp whose webview opens a WebSocket to
  wss://gate-obt.nqf.qq.com/prod/ws?platform=...&os=...&ver=...&code=<CODE>&openID=
  That URL string stays in the private memory of the current user's own QQ.exe processes
  (renderer / network service). This tool uses the Win32 ReadProcessMemory API (through
  scripts/mem-scan-code.py) to scan only those QQ.exe processes for the gateway URL and
  extracts the `code` query parameter. It is strictly read-only and needs no proxy or TLS
  interception, and it has no third-party Python dependencies.

Typical use (Windows PC with QQ running and logged in):
  1. Run this tool first.
  2. Completely close and reopen the "QQ经典农场" miniapp in QQ (this mints a fresh code).
  3. The tool prints the code, or submits it straight to a running farmd console with
     --submit/--token (a single-account server needs no --account).
"""

import argparse
import importlib.util
import json
import os
import sys
import time
import urllib.error
import urllib.request

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
SCANNER_PATH = os.path.join(ROOT, "scripts", "mem-scan-code.py")
DEFAULT_CANDIDATES = os.path.join(ROOT, "data", "session-candidates.json")


def load_scanner():
    """Loads scripts/mem-scan-code.py as a module without running its CLI main()."""
    spec = importlib.util.spec_from_file_location("mem_scan_code", SCANNER_PATH)
    if spec is None or spec.loader is None:
        raise RuntimeError(f"cannot load scanner: {SCANNER_PATH}")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def load_known_codes(path):
    """Returns codes already stored in the candidates JSON file."""
    try:
        with open(path, "r", encoding="utf-8") as fh:
            data = json.load(fh)
    except Exception:
        return set()
    out = set()
    if isinstance(data, list):
        for item in data:
            if isinstance(item, dict) and item.get("code"):
                out.add(str(item["code"]))
    elif isinstance(data, dict) and data.get("code"):
        out.add(str(data["code"]))
    return out


def http_json(method, url, token, payload=None, timeout=30):
    """Sends a JSON request to the farmd HTTP API and returns (http_status, parsed_json)."""
    body = None
    # Cloudflare on the public domain rejects Python's default urllib user agent with 1010.
    headers = {
        "X-Admin-Token": token,
        "Accept": "application/json",
        "User-Agent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36",
    }
    if payload is not None:
        body = json.dumps(payload).encode("utf-8")
        headers["Content-Type"] = "application/json"
    req = urllib.request.Request(url, data=body, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            raw = resp.read().decode("utf-8", errors="replace")
            return resp.status, json.loads(raw) if raw.strip() else {}
    except urllib.error.HTTPError as exc:
        raw = exc.read().decode("utf-8", errors="replace")
        try:
            parsed = json.loads(raw)
        except Exception:
            parsed = {"error": raw.strip() or str(exc)}
        return exc.code, parsed


def submit_code(base_url, token, account_id, label, code):
    """Submits the captured code to farmd, adding a new account or updating an existing one.

    Returns True when farmd accepts the code (HTTP 200). Expired codes typically come back
    as HTTP 400 "登录 code 验证失败", in which case the caller keeps scanning.
    """
    base = base_url.rstrip("/")
    status_code, status = http_json("GET", f"{base}/api/status", token, timeout=20)
    if status_code != 200 or not status.get("ok"):
        raise RuntimeError(f"读取 /api/status 失败（HTTP {status_code}）：{status.get('error') or status}")
    accounts = (status.get("data") or {}).get("accounts") or []

    def describe(items):
        return "；".join(f"{a.get('id')}（{a.get('name') or a.get('label') or '未登录'}，{a.get('state')}）" for a in items)

    target = None
    if account_id:
        target = next((a for a in accounts if a.get("id") == account_id), None)
    elif len(accounts) == 1:
        target = accounts[0]
    elif len(accounts) > 1:
        print(f"服务器上有多个账号：{describe(accounts)}")
        print("请用 --account <账号ID> 指定要更新的账号。")
        return False

    if target is not None:
        print(f"提交 code 到账号 {target.get('id')}（{target.get('name') or target.get('label') or ''}）…")
        status_code, reply = http_json(
            "POST", f"{base}/api/accounts/{target.get('id')}/code", token, {"code": code}, timeout=60
        )
        if status_code != 200 or not reply.get("ok"):
            print(f"提交失败（HTTP {status_code}）：{reply.get('error') or reply}")
            return False
        target_id = target.get("id")
    else:
        print("服务器上没有账号，直接添加新账号…")
        payload = {"code": code}
        if label:
            payload["label"] = label
        status_code, reply = http_json("POST", f"{base}/api/accounts", token, payload, timeout=60)
        if status_code != 200 or not reply.get("ok"):
            print(f"添加失败（HTTP {status_code}）：{reply.get('error') or reply}")
            return False
        target_id = (reply.get("data") or {}).get("id")

    print(f"✅ 服务器已接受 code，等待账号连接（账号 {target_id}）…")
    deadline = time.time() + 30
    while time.time() < deadline:
        time.sleep(2)
        try:
            _, now = http_json("GET", f"{base}/api/status", token, timeout=20)
        except Exception:
            continue
        if not now.get("ok"):
            continue
        for account in (now.get("data") or {}).get("accounts") or []:
            if account.get("id") != target_id:
                continue
            state = account.get("state")
            user = account.get("user") or {}
            if state == "running":
                print(
                    f"🎉 账号已运行：{account.get('name') or account.get('label')} "
                    f"Lv{user.get('level')} 金币={user.get('gold')} 状态={state}"
                )
                return True
            if state == "waiting_code":
                print(f"账号回到 waiting_code：{account.get('lastError')}")
                return False
    print("code 已被服务器接受；请稍后在控制台查看账号状态。")
    return True


def main():
    parser = argparse.ArgumentParser(
        description="快速获取 QQ经典农场 登录 code（Windows 本机 QQ 小程序内存扫描，只读）"
    )
    parser.add_argument("--seconds", type=int, default=120, help="最长扫描等待秒数，默认 120")
    parser.add_argument("--interval", type=float, default=1.0, help="每轮扫描之间的间隔秒数")
    parser.add_argument("--exclude", default="", help="额外忽略的旧 code，逗号分隔")
    parser.add_argument("--candidates", default=DEFAULT_CANDIDATES, help="候选 code 保存路径")
    parser.add_argument("--submit", default="", help="farmd 服务地址，如 https://farm.example.com；留空只打印 code")
    parser.add_argument("--token", default="", help="管理员 Token（也可用环境变量 FARM_ADMIN_TOKEN / ADMIN_TOKEN）")
    parser.add_argument("--account", default="", help="要更新 code 的账号 ID；服务器只有一个账号时可省略")
    parser.add_argument("--label", default="", help="添加新账号时的备注名（仅服务器没有账号时使用）")
    args = parser.parse_args()

    if os.name != "nt":
        print("这个内存扫描工具只支持 Windows（需要本机登录 QQNT 并打开 QQ经典农场 小程序）。")
        print("请在 Windows 电脑上运行并加 --submit 提交，或把获取到的 code 粘贴到控制台「手动添加账号 / 更新登录 code」。")
        return 2

    try:
        sys.stdout.reconfigure(errors="replace")
    except Exception:
        pass
    try:
        scanner = load_scanner()
    except Exception as exc:
        print(f"加载扫描脚本失败：{exc}")
        return 2

    token = args.token or os.environ.get("FARM_ADMIN_TOKEN") or os.environ.get("ADMIN_TOKEN") or ""
    if args.submit and not token:
        print("使用 --submit 时必须提供管理员 Token：--token <TOKEN> 或设置环境变量 FARM_ADMIN_TOKEN。")
        return 2

    candidates_path = os.path.abspath(args.candidates)
    excluded = load_known_codes(candidates_path)
    excluded.update(item.strip() for item in args.exclude.split(",") if item.strip())
    seen = set()

    print("=" * 60)
    print("QQ经典农场 登录 code 获取工具（Windows 本机小程序内存扫描，只读）")
    print("原理：读取当前用户 QQ.exe 进程内存里的网关 WebSocket URL，提取其中的 code 参数。")
    print("")
    print("请按顺序操作：")
    print("  1. 打开 PC QQ 并进入「QQ经典农场」小程序")
    print("  2. 如果小程序已经开着，请完全关闭后重新打开（会生成新的 code）")
    print(f"  3. 工具会在最多 {args.seconds} 秒内持续扫描，发现新 code 后自动处理")
    if args.submit:
        print(f"  4. 找到后自动提交到 {args.submit} 并等待账号运行")
    else:
        print("  4. 找到后复制 code，到控制台「手动添加 / 提交 code」粘贴（有效期约 2 分钟）")
    print("=" * 60)
    sys.stdout.flush()

    deadline = time.time() + max(5, args.seconds)
    pass_no = 0
    while time.time() < deadline:
        started = time.time()
        pass_no += 1
        pids = scanner.list_qq_pids()
        if not pids:
            print("没有找到 QQ.exe 进程：请先启动并登录 PC QQ。")
            time.sleep(max(2.0, args.interval))
            continue

        candidates = []
        for pid in pids:
            if time.time() >= deadline:
                break
            codes, scanned = scanner.scan_process(pid, min(deadline, time.time() + 25))
            for code in codes:
                if code in excluded or code in seen:
                    continue
                seen.add(code)
                candidates.append(code)
                print(f"发现新的登录 code：{code}")
                sys.stdout.flush()

        if candidates:
            for code in candidates:
                excluded.add(code)
                if not args.submit:
                    scanner.save_candidates(
                        [{"code": code, "firstSeenAt": scanner.now_iso()}], candidates_path
                    )
                    print("")
                    print(f"FOUND_CODE={code}")
                    print("请尽快粘贴到控制台（code 有效期约 2 分钟），或下次加上 --submit 自动提交。")
                    return 0
                try:
                    if submit_code(args.submit, token, args.account, args.label, code):
                        scanner.save_candidates(
                            [{"code": code, "firstSeenAt": scanner.now_iso()}], candidates_path
                        )
                        return 0
                except Exception as exc:
                    print(f"提交出错：{exc}")
                print("这个 code 未被服务器接受（可能已过期），继续扫描新的 code…")
                sys.stdout.flush()
            if time.time() >= deadline:
                break

        print(
            f"第 {pass_no} 轮扫描完成：检查 {len(pids)} 个 QQ 进程，用时 {time.time() - started:.1f}s，"
            f"剩余 {int(max(0, deadline - time.time()))}s（请完全关闭并重新打开 QQ经典农场 小程序）"
        )
        sys.stdout.flush()
        time.sleep(max(0.5, args.interval))

    print("")
    print("超时仍未找到有效的新 code。请确认：")
    print("  1. QQ 已登录且正在运行；")
    print("  2. 在 QQ 里打开 QQ经典农场 小程序后，又完全关闭它并重新打开了一次。")
    print("如果机器上有多个 QQ 进程或使用管理员权限运行终端仍失败，可尝试以管理员身份运行本工具。")
    return 1


if __name__ == "__main__":
    sys.exit(main())
