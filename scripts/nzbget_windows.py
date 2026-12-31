"""Optional Windows NZBGet I/O helper. Run as the same user as NZBGet."""
import json
import argparse
from pathlib import Path
import ctypes as c
from ctypes import wintypes as w
import os
import time

k = c.WinDLL('kernel32')
nt = c.WinDLL('ntdll')
k.OpenProcess.argtypes = [w.DWORD, w.BOOL, w.DWORD]
k.OpenProcess.restype = w.HANDLE
k.CloseHandle.argtypes = [w.HANDLE]
k.GetExitCodeProcess.argtypes = [w.HANDLE,c.POINTER(w.DWORD)]
k.QueryFullProcessImageNameW.argtypes = [w.HANDLE,w.DWORD,w.LPWSTR,c.POINTER(w.DWORD)]
nt.NtQueryInformationProcess.argtypes = [w.HANDLE,w.ULONG,w.LPVOID,w.ULONG,w.LPVOID]
nt.NtSetInformationProcess.argtypes = [w.HANDLE,w.ULONG,w.LPVOID,w.ULONG]
IO_PRIORITY = 33

def name(handle):
    buf=c.create_unicode_buffer(1024)
    size=w.DWORD(len(buf))
    if handle and k.QueryFullProcessImageNameW(handle,0,buf,c.byref(size)):
        return buf.value.lower()
    return ''

def match(h):
    if name(h) not in UNPACK:
        return False
    basic=(c.c_size_t*6)()
    if nt.NtQueryInformationProcess(h,0,basic,c.sizeof(basic),None):
        return False
    parent=k.OpenProcess(0x1000,False,basic[5])
    try:
        return name(parent)==PARENT
    finally:
        if parent:
            k.CloseHandle(parent)

def priority(h,setting=None):
    value=w.ULONG()
    if setting is not None:
        value.value=setting
        if nt.NtSetInformationProcess(h,IO_PRIORITY,c.byref(value),c.sizeof(value)):
            return None
    if not nt.NtQueryInformationProcess(h,IO_PRIORITY,c.byref(value),c.sizeof(value),None):
        return value.value
    return None

def busy():
    try:
        data = json.loads(STATUS.read_text(encoding="utf8"))
        return 0 <= time.time()-data["updated"] < 15 and any(
            not v["paused"] and v["ageSeconds"] < 35 for v in data["streams"])
    except (KeyError, TypeError, ValueError, OSError):
        return False

def running(h):
    status=w.DWORD()
    return bool(k.GetExitCodeProcess(h,c.byref(status))) and status.value==259

def release(held):
    for pid,h in list(held.items()):
        if running(h) and priority(h)==0 and priority(h,2)!=2:
            # Retry a transient failure on the next idle poll.
            continue
        k.CloseHandle(h)
        del held[pid]

def main(persistent=False):
    held={}
    idle=time.monotonic()
    deadline=idle+6*3600
    try:
        while persistent or (time.monotonic()<deadline and time.monotonic()-idle<300):
            try:
                active=busy()
            except OSError:
                active=False
            if active:
                idle=time.monotonic()
                for pid,h in list(held.items()):
                    if not running(h):
                        k.CloseHandle(h)
                        del held[pid]
                ids=(w.DWORD*8192)()
                size=w.DWORD()
                if k.K32EnumProcesses(ids,c.sizeof(ids),c.byref(size)):
                    for pid in ids[:size.value//4]:
                        if not pid or pid in held:
                            continue
                        h=k.OpenProcess(0x1000,False,pid)
                        found=name(h) in UNPACK
                        if h:
                            k.CloseHandle(h)
                        if not found:
                            continue
                        h=k.OpenProcess(0x1600,False,pid)
                        if not h:
                            continue
                        if match(h) and priority(h)==2 and priority(h,0)==0:
                            held[pid]=h
                        else:
                            k.CloseHandle(h)
            else:
                release(held)
            time.sleep(4)
    finally:
        release(held)

if __name__ == "__main__":
    parser=argparse.ArgumentParser()
    parser.add_argument("--state", type=Path, required=True)
    parser.add_argument("--nzbget", type=Path, required=True)
    args=parser.parse_args()
    STATUS=args.state.resolve()/"status.json"
    root=args.nzbget.resolve()
    UNPACK=tuple(str(root/n).lower() for n in ("unrar.exe", "7za.exe"))
    PARENT=str(root/"nzbget.exe").lower()
    main(True)
