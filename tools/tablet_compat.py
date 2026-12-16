"""Report tablet compatibility over SSH without installing anything."""
import argparse
import os
from pathlib import Path
import shlex
import subprocess


# Installers and the read-only report use the same model, ABI and firmware check.
TARGET_CHECK = r'''
read_tablet_target() {
    tablet_model=$(tr -d '\000' </sys/firmware/devicetree/base/model) || return 1
    tablet_arch=$(uname -m) || return 1
    tablet_version=$(sed -n 's/^IMG_VERSION="\(.*\)"$/\1/p' /etc/os-release) || return 1
    tablet_digest=$(sha256sum /usr/bin/xochitl) || return 1
    tablet_digest=${tablet_digest%% *}
}
verified_tablet_target() {
    [ "$tablet_model" = 'reMarkable 2.0' ] &&
        [ "$tablet_arch" = armv7l ] &&
        [ "$tablet_version" = '3.29.2.1' ] &&
        [ "$tablet_digest" = 'dec257e07b443685a612a058119a88ede6dcba5365b81e265180785851ada6cc' ]
}
print_tablet_target() {
    printf 'Model: %s\nArchitecture: %s\nFirmware: %s\nxochitl SHA-256: %s\n' \
        "$tablet_model" "$tablet_arch" "${tablet_version:-unknown}" "$tablet_digest"
}
require_verified_tablet() {
    read_tablet_target || { echo "Cannot read tablet model or firmware identity" >&2; return 1; }
    if ! verified_tablet_target; then
        print_tablet_target >&2
        echo "No verified package for this tablet and firmware" >&2
        return 1
    fi
}
'''

REPORT = r'''
set -eu
read_tablet_target
print_tablet_target
if verified_tablet_target; then
    echo "Package target: verified"
else
    echo "Package target: unverified"
fi
'''


def run_on_tablet(host, script, data=None):
    ssh = ["ssh", "-oBatchMode=yes", "-oStrictHostKeyChecking=yes", "-oConnectTimeout=8", "--", host]
    return subprocess.run([*ssh, "sh -c " + shlex.quote(script)], input=data).returncode


def device_args(description, actions=()):
    parser = argparse.ArgumentParser(description=description)
    if actions:
        parser.add_argument("action", choices=actions)
    parser.add_argument("--host", default=os.getenv("RM_HOST", "root@remarkable"))
    return parser.parse_args()


def manage_extension(description, name, title, package, *, requires=":", inspect=":"):
    """Manage a QMD package with one install directory and no daemon."""
    args = device_args(description, ("inspect", "install", "update", "rollback", "uninstall"))
    data = package() if args.action in ("install", "update") else None
    config = f"""
name={shlex.quote(name)}
title={shlex.quote(title)}
action={args.action}
check_dependencies() {{
{requires}
}}
inspect_extra() {{
{inspect}
}}
"""
    script = Path(__file__).with_name("tablet_extension.sh").read_text()
    return run_on_tablet(args.host, TARGET_CHECK + config + script, data)


if __name__ == "__main__":
    args = device_args(__doc__)
    raise SystemExit(run_on_tablet(args.host, TARGET_CHECK + REPORT))
