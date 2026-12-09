"""Cross-build one extension in the collection's ARM Qt container."""
import argparse
import os
from pathlib import Path
import shutil
import subprocess as sp
import tempfile


TRIPLETS = {"armhf": "arm-linux-gnueabihf", "arm64": "aarch64-linux-gnu"}


def target_arch(description):
    parser = argparse.ArgumentParser(description=description)
    parser.add_argument("--arch", choices=TRIPLETS, default="armhf",
                        help="Target ABI (default: armhf for the verified reMarkable 2 build)")
    return parser.parse_args().arch


def build_directory(project, arch):
    build = project / "build"
    return build if arch == "armhf" else build / arch


def copy_ui(source, destination):
    destination.mkdir(parents=True, exist_ok=True)
    for path in source.iterdir():
        if path.is_file() and path.suffix in {'.qml', '.qmd', '.js'}:
            shutil.copyfile(path, destination / path.name)


def build_native(project, arch, script, sources, outputs):
    docker = ["docker"]
    context = os.getenv("RM_DOCKER_CONTEXT") or os.getenv("RMUC_DOCKER_CONTEXT")
    if context:
        docker += ["--context", context]
    image = f"remarkable-extensions-qt-{arch}:bookworm"
    sp.run([*docker, "build", "--build-arg", f"TABLET_ARCH={arch}", "--build-arg",
            f"QT_TRIPLET={TRIPLETS[arch]}", "-t", image, Path(__file__).resolve().parent], check=True)
    cid = sp.check_output([*docker, "create", image, "sh", script], text=True).strip()
    try:
        for name in sources:
            sp.run([*docker, "cp", project / name, f"{cid}:/src/{name}"], check=True)
        sp.run([*docker, "start", "-a", cid], check=True)
        if sp.check_output([*docker, "inspect", "--format", "{{.State.ExitCode}}", cid], text=True).strip() != "0":
            raise SystemExit("ARM compilation failed")
        # Wait until every output is present before publishing any of them.
        build = build_directory(project, arch)
        build.mkdir(parents=True, exist_ok=True)
        with tempfile.TemporaryDirectory(dir=build) as tmp:
            for name in outputs:
                staged = Path(tmp) / name
                staged.parent.mkdir(parents=True, exist_ok=True)
                sp.run([*docker, "cp", f"{cid}:/src/build/{name}", staged], check=True)
            for name in outputs:
                dest = build / name
                dest.parent.mkdir(parents=True, exist_ok=True)
                (Path(tmp) / name).replace(dest)
    finally:
        sp.run([*docker, "rm", cid], stdout=sp.DEVNULL, check=True)
