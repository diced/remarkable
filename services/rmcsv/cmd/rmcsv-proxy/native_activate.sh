# Invoked by the tablet CLI. Operates only on the standard home-based proxy installation.
set -eu
umask 077
action=$1
binary=$2
unit=rmfakecloud-proxy.service
base=/home/root/rmfakecloud
entry=$base/rmfakecloud-proxy
original=$base/rmfakecloud-proxy.before-rmcsv
install_dir=/home/root/.local/share/rmcsv/native
active=$install_dir/rmcsv-proxy

fail() { echo "$*" >&2; exit 1; }
[ "$(id -u)" = 0 ] || fail "Activation requires the tablet service owner (root)."
[ -f "$entry" ] && [ ! -L "$entry" ] || fail "The standard home-based proxy executable is missing."
case "$(systemctl show "$unit" --property=ExecStart --value)" in
  *"path=$entry "*) ;;
  *) fail "The installed service uses a different executable. Use 'serve' with its local TLS settings." ;;
esac
systemctl is-enabled --quiet "$unit" || fail "The installed native proxy service must be enabled for boot."
mkdir -p "$install_dir"
# flock releases on exit, including a power loss.
exec 9>"$install_dir/switch.lock"
flock -n 9 || fail "A native proxy switch is already running."
stage=$(mktemp -d "$base/.rmcsv-switch.XXXXXX")
trap 'rm -rf "$stage"' EXIT
printf '%s\n' '#!/bin/sh' "exec $active serve" > "$stage/launcher"
chmod 700 "$stage/launcher"

restore_original() {
  ln "$original" "$stage/restore"
  mv -f "$stage/restore" "$entry"
  systemctl restart "$unit"
}

if [ "$action" = deactivate ]; then
  if ! cmp -s "$entry" "$stage/launcher"; then
    [ -f "$original" ] && [ "$entry" -ef "$original" ] && exit 0
    fail "The active executable is not the rmcsv launcher."
  fi
  [ -f "$original" ] && [ ! -L "$original" ] || fail "The saved original proxy is missing."
  restore_original
  echo "Restored the previous native proxy service."
  exit 0
fi

for tool in cmp flock; do command -v "$tool" >/dev/null || fail "Missing $tool on tablet."; done
for host in local.appspot.com my.remarkable.com internal.cloud.remarkable.com \
  eu.tectonic.remarkable.com eu.internal.tctn.cloud.remarkable.com \
  service-manager-production-dot-remarkable-production.appspot.com; do
  awk -v h="$host" '$1=="127.0.0.1" { for(i=2;i<=NF && substr($i,1,1)!="#";i++) if($i==h) found=1 } END{exit !found}' /etc/hosts ||
    fail "Expected loopback routing for $host. See the native proxy setup guide."
done
[ -r "$base/proxy.bundle.crt" ] && [ -r "$base/proxy.key" ] || fail "Local proxy TLS credentials are missing."
# Reject an unrelated backup before changing either executable.
if [ -e "$original" ]; then
  [ -f "$original" ] && [ ! -L "$original" ] || fail "Unexpected existing rollback file."
  if ! cmp -s "$stage/launcher" "$entry" && ! [ "$entry" -ef "$original" ]; then
    fail "The installed executable has changed since rmcsv created its backup."
  fi
fi
updating=false
if cmp -s "$entry" "$stage/launcher"; then
  [ -f "$original" ] && [ -f "$active" ] || fail "Missing rollback executable."
  updating=true
  ln "$active" "$stage/prior-native"
  "$binary" prepare-native
else
  "$binary" prepare-native --from-previous-route
fi
[ -f "$original" ] || ln "$entry" "$original"
cp "$binary" "$stage/new-proxy"
chmod 700 "$stage/new-proxy"
# All three paths are on the tablet's home partition.
mv -f "$stage/new-proxy" "$active"
mv -f "$stage/launcher" "$entry"
sync
if systemctl restart "$unit"; then
  for attempt in 1 2 3 4 5 6 7 8 9 10; do
    if "$active" check-native >/dev/null 2>&1; then
      echo "Native sync is active. The tablet keeps this route across boots."
      exit 0
    fi
    sleep 1
  done
fi
if [ "$updating" = true ]; then
  mv -f "$stage/prior-native" "$active"
  systemctl restart "$unit"
  fail "The update did not become ready. Restored the previous rmcsv version and native route."
fi
restore_original
fail "The new listener did not become ready. Restored the previous native proxy."
