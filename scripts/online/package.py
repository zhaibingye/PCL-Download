"""构建并打包纯直连测试版；只收录明确指定的文件，不执行启动器。"""

import argparse
from hashlib import sha256
import io
import os
from pathlib import Path
import subprocess
import tarfile
import tempfile
import zipfile


ROOT = Path(__file__).resolve().parents[2]


def build(system: str, output: Path) -> bytes:
    env = dict(os.environ, GOOS=system, GOARCH="amd64", CGO_ENABLED="0", GOWORK="off")
    target = "./cmd/" + output.stem

    def go(*args: str) -> str:
        return subprocess.check_output(
            ["go", *args], cwd=ROOT / "online", env=env, encoding="utf-8"
        ).strip()

    go("build", "-mod=readonly", "-trimpath", "-buildvcs=false", "-o", str(output), target)
    # 只取当前平台/命令实际依赖的模块，不把整份本地模块缓存打包。
    fmt = "{{with .Module}}{{if not .Main}}{{.Path}}|{{.Version}}|{{.Dir}}{{end}}{{end}}"
    modules = go("list", "-mod=readonly", "-deps", "-f", fmt, target)
    parts = [go("version").encode(), (Path(go("env", "GOROOT")) / "LICENSE").read_bytes()]
    for module in sorted(set(modules.splitlines()) - {""}):
        name, version, folder = module.split("|", 2)
        notices = sorted(f for f in Path(folder).iterdir()
                         if f.is_file() and f.stem.upper() in {"LICENSE", "LICENCE", "NOTICE", "COPYING"})
        if not notices:
            raise SystemExit(f"请先核对以下依赖的许可文件：{name} {version}")
        parts.append(f"===== {name} {version} =====".encode())
        parts.extend(f.read_bytes() for f in notices)
    return b"\n\n".join(parts)


def package(system: str, out: Path, launcher: Path | None) -> None:
    windows = system == "windows"
    binary = "pcl-online.exe" if windows else "pcl-signal"
    out.mkdir(parents=True, exist_ok=True)
    archive = out / ("PCL-Download-online-win-x64.zip" if windows else "pcl-signal-linux-amd64.tar.gz")
    files = {"LICENCE": (ROOT / "LICENCE").read_bytes()}
    if windows:
        if not launcher or not launcher.is_file():
            raise SystemExit("请用 --launcher 指定同一提交构建的 PCL 可执行文件。")
        files["PCL-Download.exe"] = launcher.read_bytes()
        if not files["PCL-Download.exe"].startswith(b"MZ"):
            raise SystemExit("启动器不是 Windows 可执行文件。")
    elif launcher is not None:
        raise SystemExit("信令服务包不能携带启动器。")

    with tempfile.TemporaryDirectory() as temp:
        exe = Path(temp) / binary
        files["Go-NOTICES.txt"] = build(system, exe)
        files[binary] = exe.read_bytes()
    files["online-deploy.md"] = (ROOT / "docs/online-deploy.md").read_bytes()
    files["online-acceptance.md"] = (ROOT / "docs/online-acceptance.md").read_bytes()
    files["SHA256SUMS.txt"] = "".join(
        f"{sha256(data).hexdigest()}  {name}\n" for name, data in files.items()
    ).encode()

    if windows:
        with zipfile.ZipFile(archive, "w", zipfile.ZIP_DEFLATED) as z:
            for name, data in files.items():
                z.writestr(name, data)
        with zipfile.ZipFile(archive) as z:
            if any(z.read(name) != data for name, data in files.items()):
                raise SystemExit("测试版 ZIP 校验失败。")
    else:
        with tarfile.open(archive, "w:gz") as tar:
            for name, data in files.items():
                info = tarfile.TarInfo(name)
                info.mode = 0o755 if name == binary else 0o644
                info.size = len(data)
                tar.addfile(info, io.BytesIO(data))
        with tarfile.open(archive, "r:gz") as tar:
            if any(tar.extractfile(name).read() != data for name, data in files.items()):
                raise SystemExit("信令服务压缩包校验失败。")
    checksum = f"{sha256(archive.read_bytes()).hexdigest()}  {archive.name}"
    archive.with_name(archive.name + ".sha256").write_bytes((checksum + "\n").encode())
    print(checksum)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("system", choices=("windows", "linux"))
    parser.add_argument("--launcher", type=Path)
    parser.add_argument("--out", type=Path, default=ROOT / "bin/online")
    options = parser.parse_args()
    package(options.system, options.out, options.launcher)
