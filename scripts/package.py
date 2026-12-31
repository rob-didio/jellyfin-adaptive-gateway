"""Build local amd64 archives from this checkout. Nothing is published."""
import argparse
import hashlib
import os
import re
from pathlib import Path
import subprocess
import tarfile
import tempfile
import zipfile

ROOT = Path(__file__).resolve().parents[1]
VERSION = (ROOT / "VERSION").read_text(encoding="ascii").strip()
if not re.fullmatch(r"(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)(?:-(?:alpha|beta|rc)\.[1-9][0-9]*)?", VERSION):
    raise ValueError("Expected a version such as 1.0.0 or 1.0.0-beta.1")
DIST = ROOT / "dist" / VERSION
NAME = "adaptive-gateway-" + VERSION


def run(*cmd, env=None):
    subprocess.run(cmd, cwd=ROOT, check=True, env=env)


def build(directory, target):
    binary = directory / ("gateway.exe" if target == "windows" else "gateway")
    run("go", "build", "-trimpath", "-buildvcs=false", "-ldflags=-s -w",
        "-o", binary, ".", env=dict(os.environ, GOOS=target, GOARCH="amd64", CGO_ENABLED="0"))
    paths = [binary, ROOT / "LICENSE", ROOT / "README.md", ROOT / "INSTALL.md",
             ROOT / "BETA.md", ROOT / "examples/policy.json", ROOT / "docs/dashboard.png",
             ROOT / "docs/setup.png"]
    prefix = f"{NAME}-{target}-amd64"
    if target == "windows":
        path = DIST / (prefix + ".zip")
        with zipfile.ZipFile(path, "w", zipfile.ZIP_DEFLATED) as z:
            z.write(binary, prefix + "/gateway.exe")
            for file in paths[1:] + [ROOT / "scripts/nzbget_windows.py"]:
                z.write(file, prefix + "/" + file.relative_to(ROOT).as_posix())
            z.write(ROOT / "scripts/Start Gateway.cmd", prefix + "/Start Gateway.cmd")
    else:
        path = DIST / (prefix + ".tar.gz")
        with tarfile.open(path, "w:gz") as tar:
            launcher = ROOT / "scripts/start.sh"
            for file in paths + [launcher]:
                name = file.name if file in (binary, launcher) else file.relative_to(ROOT).as_posix()
                info = tar.gettarinfo(str(file), prefix + "/" + name)
                info.mode = 0o755 if file in (binary, launcher) else 0o644
                info.uid = info.gid = 0
                info.uname = info.gname = ""
                with file.open("rb") as f:
                    tar.addfile(info, f)
    return path


def plugin():
    run("dotnet", "build", "plugin", "-c", "Release")
    path = DIST / (NAME + "-plugin-jellyfin-12.4.zip")
    dll = ROOT / "plugin/bin/Release/net10.0/Jellyfin.Plugin.AdaptiveGateway.dll"
    with zipfile.ZipFile(path, "w", zipfile.ZIP_DEFLATED) as z:
        z.write(dll, "AdaptiveGateway/" + dll.name)
        z.write(ROOT / "INSTALL.md", "AdaptiveGateway/INSTALL.md")
        z.write(ROOT / "LICENSE", "AdaptiveGateway/LICENSE")
        for image in ("docs/setup.png", "docs/dashboard.png"):
            z.write(ROOT / image, "AdaptiveGateway/" + image)
    return path


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--plugin", action="store_true", help="also build the Jellyfin dashboard")
    parser.add_argument("--source", action="store_true", help="include the committed source tree")
    args = parser.parse_args()
    DIST.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory() as tmp:
        files = [build(Path(tmp), target) for target in ("windows", "linux")]
    if args.plugin:
        files.append(plugin())
    if args.source:
        run("git", "diff", "--exit-code", "--quiet", "HEAD", "--")
        source = DIST / (NAME + "-source.zip")
        run("git", "archive", "--format=zip", "--prefix=" + NAME + "/", "-o", source, "HEAD")
        files.append(source)
    with (DIST / "SHA256SUMS").open("w", encoding="ascii", newline="\n") as sums:
        for path in files:
            print(path.name)
            sums.write(f"{hashlib.sha256(path.read_bytes()).hexdigest()}  {path.name}\n")
