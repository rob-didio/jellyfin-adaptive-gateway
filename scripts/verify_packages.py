"""Validate the four release files before uploading them. Run after package.py --plugin --source."""
import hashlib
import os
import stat
import subprocess
import tarfile
import tempfile
import zipfile
from pathlib import Path, PurePosixPath

from package import DIST, NAME, ROOT, VERSION


def require(value, message):
    if not value:
        raise ValueError(message)


def member_names(names, root):
    names = list(names)
    require(len(names) == len(set(names)), "duplicate archive paths")
    for name in names:
        path = PurePosixPath(name)
        require(name.startswith(root + "/") and ".." not in path.parts and "\\" not in name,
                f"unexpected archive path {name}")


def verify():
    windows = NAME + "-windows-amd64"
    linux = NAME + "-linux-amd64"
    plugin = NAME + "-plugin-jellyfin-12.4"
    source = NAME + "-source"
    expected = {windows + ".zip", linux + ".tar.gz", plugin + ".zip", source + ".zip"}
    lines = (DIST / "SHA256SUMS").read_text(encoding="ascii").splitlines()
    require(len(lines) == len(expected), "wrong checksum count")
    for line in lines:
        digest, name = line.split("  ")
        require(name in expected, "unexpected checksum entry")
        expected.remove(name)
        require(hashlib.sha256((DIST / name).read_bytes()).hexdigest() == digest, name)
    shared = ["README.md", "LICENSE", "INSTALL.md", "BETA.md", "examples/policy.json",
              "docs/setup.png", "docs/dashboard.png"]
    with zipfile.ZipFile(DIST / (windows + ".zip")) as z:
        member_names(z.namelist(), windows)
        require(z.testzip() is None, "corrupt Windows archive")
        require(z.read(windows + "/gateway.exe")[:2] == b"MZ", "missing Windows executable")
        require(b"gateway.exe" in z.read(windows + "/Start Gateway.cmd"), "launcher missing")
        for path in shared:
            require(z.read(windows + "/" + path) == (ROOT / path).read_bytes(), path)
    with tarfile.open(DIST / (linux + ".tar.gz")) as t:
        member_names(t.getnames(), linux)
        for entry in t:
            require(entry.isfile() and not entry.uname and not entry.gname, "unexpected metadata")
        for path in shared:
            require(t.extractfile(linux + "/" + path).read() == (ROOT / path).read_bytes(), path)
        for path in ("gateway", "start.sh"):
            require(t.getmember(linux + "/" + path).mode & stat.S_IXUSR, "executable bit missing")
        binary = t.extractfile(linux + "/gateway").read()
        require(binary[:4] == b"\x7fELF", "missing Linux executable")
        if os.name == "posix" and os.uname().sysname == "Linux" and os.uname().machine == "x86_64":
            with tempfile.TemporaryDirectory() as tmp:
                exe = Path(tmp) / "gateway"
                exe.write_bytes(binary)
                exe.chmod(0o700)
                require(subprocess.check_output([exe, "-version"], text=True, timeout=10).strip() == VERSION,
                        "archive version mismatch")
    with zipfile.ZipFile(DIST / (plugin + ".zip")) as z:
        member_names(z.namelist(), "AdaptiveGateway")
        require(z.read("AdaptiveGateway/Jellyfin.Plugin.AdaptiveGateway.dll")[:2] == b"MZ",
                "plugin DLL missing")
        require(z.read("AdaptiveGateway/LICENSE") == (ROOT / "LICENSE").read_bytes(), "plugin license")
    with zipfile.ZipFile(DIST / (source + ".zip")) as z:
        member_names(z.namelist(), NAME)
        require(z.testzip() is None and z.read(NAME + "/VERSION").decode().strip() == VERSION,
                "source archive mismatch")
        require(z.read(NAME + "/LICENSE") == (ROOT / "LICENSE").read_bytes(), "source license")
    print(f"Verified all downloads and checksums for v{VERSION}")


if __name__ == "__main__":
    verify()
