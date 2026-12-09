"""Build the manifest and tar stream consumed by the tablet installers."""
import hashlib
import io
import tarfile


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
