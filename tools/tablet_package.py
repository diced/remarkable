"""Build the manifest and tar stream consumed by the tablet installers."""
import hashlib
import io
import tarfile


def staged_files(root, ui, *, binaries=(), source="tablet"):
    """Read only the named package inputs from the verified RM2 build."""
    build = root / "build/tablet"
    inputs = {name: root / source / "ui" / name for name in ui}
    if binaries:
        inputs["native/qmldir"] = root / source / "native/qmldir"
    files = {}
    for name in (*inputs, *binaries):
        path = build / name
        if not path.is_file():
            raise SystemExit(f"Missing {name}. Run python3 scripts/build-tablet.py.")
        data = path.read_bytes()
        if name in inputs:
            if data != inputs[name].read_bytes():
                raise SystemExit(f"Stale {name}. Run python3 scripts/build-tablet.py.")
        elif len(data) < 52 or data[:6] != b"\x7fELF\x01\x01" or data[18:20] != b"\x28\x00":
            raise SystemExit(f"Expected an ARM32 tablet binary for {name}. Rebuild with --arch armhf.")
        files[name] = data
    return files


def manifest(files):
    return "".join(
        f"{hashlib.sha256(data).hexdigest()}  {name}\n"
        for name, data in sorted(files.items())
    ).encode()


def archive(files, executables=()):
    members = {**files, "MANIFEST": manifest(files)}
    output = io.BytesIO()
    with tarfile.open(fileobj=output, mode="w:gz", format=tarfile.USTAR_FORMAT) as tar:
        for name, data in members.items():
            item = tarfile.TarInfo(name)
            item.size = len(data)
            item.mode = 0o700 if name in executables else 0o600
            tar.addfile(item, io.BytesIO(data))
    return output.getvalue()
