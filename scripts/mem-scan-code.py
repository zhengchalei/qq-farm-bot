#!/usr/bin/env python3
"""mem-scan-code.py extracts the farm gateway login code from QQ miniapp process memory.

QQ blocks the devtools QR login flow (-3000), so the working community path is capturing the
WebSocket handshake URL wss://gate-obt.nqf.qq.com/prod/ws?...&code=<code>. Instead of a system
proxy and TLS interception, this script reads the committed private memory of QQ.exe processes
(renderer and network service) and searches for the gateway URL string, then parses its code
parameter. It only reads memory of the current user's own QQ processes and changes nothing; the
loop keeps rescanning until a fresh URL appears after the player reopens the farm miniapp.
"""

import argparse
import ctypes
import ctypes.wintypes as wt
import json
import os
import re
import subprocess
import sys
import time
from datetime import datetime, timezone

PROCESS_VM_READ = 0x0010
PROCESS_QUERY_INFORMATION = 0x0400
MEM_COMMIT = 0x1000
MEM_PRIVATE = 0x20000
MEM_MAPPED = 0x40000
PAGE_GUARD = 0x100
PAGE_NOACCESS = 0x01
READABLE_PROTECT = {0x02, 0x04, 0x08, 0x20, 0x40, 0x80}
MAX_USER_ADDRESS = 0x7FFFFFFF0000
CHUNK_SIZE = 8 * 1024 * 1024

# Patterns that appear inside the gateway WebSocket URL stored as UTF-8 or UTF-16LE.
PATTERNS = [
    b"gate-obt.nqf.qq.com",
    "gate-obt.nqf.qq.com".encode("utf-16-le"),
    b"/prod/ws?platform=",
    "/prod/ws?platform=".encode("utf-16-le"),
]
CODE_RE = re.compile(r"code=([A-Za-z0-9_-]{16,128})")


class MEMORY_BASIC_INFORMATION(ctypes.Structure):
    """Win64 MEMORY_BASIC_INFORMATION layout returned by VirtualQueryEx."""

    _fields_ = [
        ("BaseAddress", ctypes.c_void_p),
        ("AllocationBase", ctypes.c_void_p),
        ("AllocationProtect", wt.DWORD),
        ("PartitionId", wt.WORD),
        ("RegionSize", ctypes.c_size_t),
        ("State", wt.DWORD),
        ("Protect", wt.DWORD),
        ("Type", wt.DWORD),
    ]


kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
kernel32.OpenProcess.restype = wt.HANDLE
kernel32.OpenProcess.argtypes = [wt.DWORD, wt.BOOL, wt.DWORD]
kernel32.CloseHandle.argtypes = [wt.HANDLE]
kernel32.VirtualQueryEx.restype = ctypes.c_size_t
kernel32.VirtualQueryEx.argtypes = [wt.HANDLE, ctypes.c_void_p, ctypes.POINTER(MEMORY_BASIC_INFORMATION), ctypes.c_size_t]
kernel32.ReadProcessMemory.restype = wt.BOOL
kernel32.ReadProcessMemory.argtypes = [wt.HANDLE, ctypes.c_void_p, ctypes.c_void_p, ctypes.c_size_t, ctypes.POINTER(ctypes.c_size_t)]


def list_qq_pids():
    """Returns PIDs of running QQ.exe processes via tasklist (no third-party modules needed)."""
    try:
        out = subprocess.check_output(
            ["tasklist", "/FI", "IMAGENAME eq QQ.exe", "/FO", "CSV", "/NH"],
            stderr=subprocess.DEVNULL,
        )
    except Exception:
        return []
    text = out.decode("mbcs", errors="ignore")
    return [int(m.group(1)) for m in re.finditer(r'"QQ\.exe"\s*,\s*"(\d+)"', text, re.IGNORECASE)]


def extract_code_from_bytes(chunk, hit_index):
    """Extracts the code query parameter from the URL text around a pattern hit position."""
    start = max(0, hit_index - 512)
    end = min(len(chunk), hit_index + 2048)
    window = chunk[start:end]
    # Try UTF-8/ASCII first, then UTF-16LE (Chromium sometimes stores strings as wide chars).
    for decoder in (lambda b: b.decode("latin-1", errors="ignore"), lambda b: b.decode("utf-16-le", errors="ignore")):
        try:
            text = decoder(window)
        except Exception:
            continue
        m = CODE_RE.search(text)
        if not m:
            continue
        code = m.group(1)
        if re.fullmatch(r"0+|1+|true|false|null|undefined", code, re.IGNORECASE):
            continue
        return code
    return None


def scan_process(pid, deadline):
    """Scans readable private/mapped regions of one process for gateway URLs and returns codes."""
    handle = kernel32.OpenProcess(PROCESS_VM_READ | PROCESS_QUERY_INFORMATION, False, pid)
    if not handle:
        print(f"[mem-scan] pid={pid} cannot open process (error={ctypes.get_last_error()})", flush=True)
        return [], 0
    codes = []
    scanned = 0
    try:
        address = 0
        mbi = MEMORY_BASIC_INFORMATION()
        buf = ctypes.create_string_buffer(CHUNK_SIZE)
        bytes_read = ctypes.c_size_t(0)
        while address < MAX_USER_ADDRESS and time.time() < deadline:
            if not kernel32.VirtualQueryEx(handle, ctypes.c_void_p(address), ctypes.byref(mbi), ctypes.sizeof(mbi)):
                break
            base = mbi.BaseAddress or 0
            size = mbi.RegionSize
            prot = mbi.Protect & 0xFF
            readable = (
                mbi.State == MEM_COMMIT
                and (mbi.Protect & PAGE_GUARD) == 0
                and (mbi.Protect & PAGE_NOACCESS) == 0
                and prot in READABLE_PROTECT
                and mbi.Type in (MEM_PRIVATE, MEM_MAPPED)
                and size <= 256 * 1024 * 1024
            )
            if readable and size > 0:
                offset = 0
                while offset < size and time.time() < deadline:
                    to_read = min(CHUNK_SIZE, size - offset)
                    ok = kernel32.ReadProcessMemory(
                        handle, ctypes.c_void_p(base + offset), buf, to_read, ctypes.byref(bytes_read)
                    )
                    if ok and bytes_read.value:
                        data = buf.raw[: bytes_read.value]
                        scanned += len(data)
                        for pattern in PATTERNS:
                            pos = data.find(pattern)
                            while pos >= 0:
                                code = extract_code_from_bytes(data, pos)
                                if code and code not in codes:
                                    codes.append(code)
                                pos = data.find(pattern, pos + 1)
                    offset += to_read
            address = base + size
    finally:
        kernel32.CloseHandle(handle)
    return codes, scanned


def now_iso():
    """Returns the current UTC time as an ISO-8601 string for candidate timestamps."""
    current = datetime.now(timezone.utc)
    return current.strftime("%Y-%m-%dT%H:%M:%S.") + f"{current.microsecond // 1000:03d}Z"


def save_candidates(candidates, path):
    """Writes newly discovered codes with their first-seen time for the Node CLI to validate."""
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8") as fh:
        json.dump(candidates, fh, ensure_ascii=False, indent=2)


def main():
    parser = argparse.ArgumentParser(description="Scan QQ.exe memory for the farm gateway login code")
    parser.add_argument("--seconds", type=int, default=0, help="0 = single pass; >0 = keep scanning until found or timeout")
    parser.add_argument("--interval", type=float, default=2.0, help="pause between passes in loop mode")
    parser.add_argument("--exclude", default="", help="comma-separated stale codes that must be ignored")
    parser.add_argument("--candidates", default=os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))), "data", "session-candidates.json"))
    args = parser.parse_args()

    # Codes listed by the caller were already known to be stale or invalid; keep scanning past them.
    excluded = {item.strip() for item in args.exclude.split(",") if item.strip()}
    deadline_total = time.time() + args.seconds if args.seconds > 0 else 0
    pass_no = 0
    while True:
        pass_no += 1
        started = time.time()
        pids = list_qq_pids()
        candidates = []
        seen = set()
        for pid in pids:
            deadline = time.time() + 25
            codes, scanned = scan_process(pid, deadline)
            print(f"[mem-scan] pid={pid} scanned {scanned / 1048576:.1f} MiB, {len(codes)} candidate(s)", flush=True)
            for code in codes:
                if code in seen:
                    continue
                seen.add(code)
                if code in excluded:
                    print(f"[mem-scan] pid={pid} ignoring stale code {code[:8]}…", flush=True)
                    continue
                candidates.append({"code": code, "firstSeenAt": now_iso()})
                print(f"[mem-scan] pid={pid} found NEW code {code[:8]}… (len={len(code)})", flush=True)
        elapsed = time.time() - started
        print(f"[mem-scan] pass {pass_no}: {len(pids)} QQ processes, {len(candidates)} new candidate(s), {elapsed:.1f}s", flush=True)
        if candidates:
            save_candidates(candidates, args.candidates)
            print(f"FOUND_CODE={candidates[0]['code']}", flush=True)
            return 0
        if deadline_total and time.time() >= deadline_total:
            print("[mem-scan] timeout without finding a code", flush=True)
            return 1
        if args.seconds <= 0:
            return 2
        time.sleep(args.interval)


if __name__ == "__main__":
    sys.exit(main())
