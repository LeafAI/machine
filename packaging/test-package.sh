#!/bin/sh
# Inspect built package payloads and verify secure, idempotent config creation.
set -eu
format=${1:?expected deb or pkg}
package=${2:?package path required}
stage=$(mktemp -d "${TMPDIR:-/tmp}/machine-package-test.XXXXXXXX")
trap 'rm -rf "$stage"' EXIT
trap 'exit 1' HUP INT TERM

case "$format" in
    deb)
        dpkg-deb --info "$package"
        dpkg-deb -x "$package" "$stage/root"
        dpkg-deb -e "$package" "$stage/control"
        [ -x "$stage/control/postinst" ] && [ -x "$stage/control/prerm" ]
        sh -n "$stage/control/postinst"
        sh -n "$stage/control/prerm"
        grep -Fx 'ExecStart=/usr/bin/machine' "$stage/root/usr/lib/systemd/user/machine.service"
        prefix="$stage/root/usr"
        ;;
    pkg)
        pkgutil --expand-full "$package" "$stage/expanded"
        binary=$(find "$stage/expanded" -type f -path '*/usr/local/bin/machine' -print)
        [ -n "$binary" ]
        prefix=${binary%/bin/machine}
        plutil -lint "$prefix/share/machine/com.leafai.machine.plist"
        ;;
    *) exit 1 ;;
esac
[ -x "$prefix/bin/machine" ]
[ -x "$prefix/bin/machine-service" ]
sh -n "$prefix/bin/machine-service"
"$prefix/bin/machine" --help
export HOME="$stage/home"
mkdir "$HOME"
"$prefix/bin/machine-service" init
config="$HOME/.config/machine.yaml"
[ -f "$config" ] && [ ! -L "$config" ]
case "$(uname -s)" in
    Linux) mode=$(stat -c '%a' "$config") ;;
    Darwin) mode=$(stat -f '%Lp' "$config") ;;
esac
[ "$mode" = 600 ]
grep -Eq '^api_key: "[0-9a-f]{64}"$' "$config"
grep -Fx 'auth_required: true' "$config"
cp "$config" "$stage/original"
"$prefix/bin/machine-service" init
cmp "$config" "$stage/original"
