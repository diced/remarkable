# Shared by single-directory extensions. The caller supplies the firmware check,
# name, title, action and extension-specific checks before this script.
set -eu
umask 077
share=/home/root/.local/share
app=$share/$name
qrr=/home/root/xovi/exthome/qt-resource-rebuilder
patch=$qrr/$name.qmd

fail() { echo "$*" >&2; exit 1; }
absent() { [ ! -e "$1" ] && [ ! -L "$1" ]; }
regular() { [ -f "$1" ] && [ ! -L "$1" ]; }
home_dir() {
    [ -d "$1" ] && [ "$(readlink -f "$1")" = "$1" ] &&
        [ "$(stat -c %d "$1")" = "$(stat -c %d /home)" ] || fail "Unexpected directory: $1"
}
verify() {
    home_dir "$1"
    regular "$1/.$2-owner" && [ "$(cat "$1/.$2-owner")" = "$2-1" ] || fail "Unrecognized package: $1"
    regular "$1/$2.qmd" || fail "Missing or unexpected QMD: $1"
    regular "$1/MANIFEST" || fail "Missing manifest: $1"
    (cd "$1" && sha256sum -c MANIFEST >/dev/null) || fail "Package has local edits: $1"
}
owned() {
    verify "$share/$1" "$1"
    regular "$qrr/$1.qmd" && [ "$qrr/$1.qmd" -ef "$share/$1/$1.qmd" ] || fail "QMD ownership mismatch: $1"
}
stage_package() {
    stage=$(mktemp -d "$share/.$name-stage.XXXXXX")
    trap 'if [ -d "$stage" ]; then rm -rf "$stage"; fi' EXIT
    (cd "$stage" && tar -xzf -)
    verify "$stage" "$name"
}
replace() {
    backup=$(mktemp -d "$share/.$name-previous.XXXXXX")
    ln "$1/$name.qmd" "$backup/next"
    mv "$app" "$backup/package"
    if ! mv "$1" "$app"; then mv "$backup/package" "$app"; exit 1; fi
    if ! mv -f "$backup/next" "$patch"; then mv "$app" "$1"; mv "$backup/package" "$app"; exit 1; fi
    echo "Staged $title. Previous package: $backup/package"
}

[ "$(stat -c %d /home)" != "$(stat -c %d /)" ] || fail "Home partition is not mounted"
home_dir "$share"
home_dir "$qrr"
exec 9<"$share"
flock -x 9

case "$action" in
    inspect)
        require_verified_tablet
        if absent "$app" && absent "$patch"; then
            echo "$title is not installed"
        else
            owned "$name"
            echo "$title installed"
        fi
        inspect_extra
        exit 0
        ;;
    uninstall)
        owned "$name"
        backup=$(mktemp -d "$share/.$name-disabled.XXXXXX")
        mv "$patch" "$backup/disabled.qmd"
        if ! mv "$app" "$backup/package"; then mv "$backup/disabled.qmd" "$patch"; exit 1; fi
        echo "Disabled $title. Backup: $backup"
        exit 0
        ;;
esac

require_verified_tablet
[ -f "$qrr/hashtab" ] && [ -f /home/root/xovi/extensions.d/qt-resource-rebuilder.so ] || fail "Missing qt-resource-rebuilder"
check_dependencies
case "$action" in
    install)
        absent "$app" && absent "$patch" || fail "A package already occupies a $title path"
        stage_package
        mv "$stage" "$app"
        if ! ln "$app/$name.qmd" "$patch"; then mv "$app" "$stage"; fail "QMD name collision"; fi
        echo "Installed $title for the next xochitl launch."
        ;;
    update)
        owned "$name"
        stage_package
        if cmp -s "$stage/MANIFEST" "$app/MANIFEST"; then echo "$title is up to date"; exit 0; fi
        # Identify the exact predecessor by inode, never by backup timestamps.
        ln "$patch" "$stage/.previous"
        replace "$stage"
        ;;
    rollback)
        owned "$name"
        regular "$app/.previous" || fail "No previous $title release"
        for old in "$share"/."$name"-previous.*/package; do
            if [ "$app/.previous" -ef "$old/$name.qmd" ]; then
                verify "$old" "$name"
                replace "$old"
                exit 0
            fi
        done
        fail "Previous $title release missing"
        ;;
    *) fail "Unknown extension action" ;;
esac
