"""Build local release archives. Only the GitHub workflow publishes them."""

import hashlib
import os
from pathlib import Path
import re
import subprocess
import sys
import tarfile
import tempfile
import zipfile


ROOT = Path(__file__).resolve().parents[1]
APP = "oh-my-reddit"
NUMBER = r"(?:0|[1-9][0-9]*)"
STABLE_TAG = re.compile(rf"v{NUMBER}\.{NUMBER}\.{NUMBER}")


def build(version, system, arch, output, staging):
    name = APP + (".exe" if system == "windows" else "")
    binary = staging / name
    print(f"Building {system}/{arch}", flush=True)
    subprocess.run(
        [
            "go", "build", "-trimpath", "-buildvcs=false", "-mod=readonly",
            "-ldflags", f"-s -w -X main.releaseVersion={version}",
            "-o", str(binary), ".",
        ],
        cwd=ROOT,
        env=dict(os.environ, CGO_ENABLED="0", GOOS=system, GOARCH=arch),
        check=True,
    )
    files = [binary, ROOT / "LICENSE", ROOT / "README.md"]
    stem = f"{APP}_{version}_{system}_{arch}"
    if system == "windows":
        archive = output / (stem + ".zip")
        with zipfile.ZipFile(archive, "w", zipfile.ZIP_DEFLATED) as package:
            for path in files:
                package.write(path, path.name)
    else:
        archive = output / (stem + ".tar.gz")
        with tarfile.open(archive, "w:gz") as package:
            for path in files:
                info = package.gettarinfo(str(path), arcname=path.name)
                info.mode = 0o755 if path == binary else 0o644
                info.uid = info.gid = 0
                info.uname = info.gname = ""
                with path.open("rb") as source:
                    package.addfile(info, source)
    return archive


def main():
    if len(sys.argv) != 2 or not STABLE_TAG.fullmatch(sys.argv[1]):
        sys.exit("Usage: python scripts/release.py v0.2.0")
    version = sys.argv[1]
    output = ROOT / "dist" / version
    output.mkdir(parents=True, exist_ok=True)
    checksums = []
    with tempfile.TemporaryDirectory() as tmp:
        for system in ("windows", "darwin", "linux"):
            for arch in ("amd64", "arm64"):
                archive = build(version, system, arch, output, Path(tmp))
                digest = hashlib.sha256(archive.read_bytes()).hexdigest()
                checksums.append(f"{digest}  {archive.name}\n")
    (output / "SHA256SUMS").write_bytes("".join(checksums).encode("ascii"))
    print(f"Release files in {output}")


if __name__ == "__main__":
    main()
