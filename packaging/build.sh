#!/bin/sh
set -eu

cd "$(dirname "$0")/.."
format=${1:?expected deb or pkg}
version=${VERSION:-0.1.0}
go=${GO:-go}
case "$format" in
    deb) version_pattern='^[0-9]+\.[0-9]+\.[0-9]+(~nightly\.[0-9]+)?

case "$format:$(uname -s)" in
    deb:Linux) os=linux; command -v dpkg-deb >/dev/null ;;
    pkg:Darwin) os=darwin; command -v pkgbuild >/dev/null ;;
    *) echo "Build deb on Linux and pkg on macOS" >&2; exit 1 ;;
esac

arch=$("$go" env GOHOSTARCH)
case "$arch" in
    amd64|arm64) ;;
    *) echo "Unsupported package architecture: $arch" >&2; exit 1 ;;
esac

mkdir -p dist
stage=$(mktemp -d "${TMPDIR:-/tmp}/machine-package.XXXXXXXX")
trap 'rm -rf "$stage"' EXIT
trap 'exit 1' HUP INT TERM
root="$stage/root"

if [ "$format" = deb ]; then
    prefix="$root/usr"
    share="$prefix/share/machine"
else
    prefix="$root/usr/local"
    share="$prefix/share/machine"
fi
mkdir -p "$prefix/bin" "$share"
CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" "$go" build -trimpath -o "$prefix/bin/machine" .
chmod 755 "$prefix/bin/machine"
install -m 755 packaging/machine-service "$prefix/bin/machine-service"
install -m 644 machine.example.yaml "$share/machine.example.yaml"
install -m 644 LICENSE "$share/LICENSE"

case "$format" in
    deb)
        mkdir -p "$root/DEBIAN" "$root/usr/lib/systemd/user"
        cat > "$root/DEBIAN/control" <<EOF
Package: machine
Version: $version
Section: utils
Priority: optional
Architecture: $arch
Maintainer: LeafAI <13597105+cloorc@users.noreply.github.com>
Homepage: https://github.com/LeafAI/machine
Depends: systemd, openssl, ca-certificates
Description: Authenticated shell MCP server
 Local MCP server running under an unprivileged user account.
EOF
        install -m 644 packaging/machine.service "$root/usr/lib/systemd/user/machine.service"
        install -m 755 packaging/debian/postinst "$root/DEBIAN/postinst"
        install -m 755 packaging/debian/prerm "$root/DEBIAN/prerm"
        output="dist/machine_${version}_${arch}.deb"
        dpkg-deb --root-owner-group --build "$root" "$stage/machine.deb"
        mv "$stage/machine.deb" "$output"
        ;;
    pkg)
        install -m 644 packaging/com.leafai.machine.plist "$share/com.leafai.machine.plist"
        output="dist/machine-${version}-${arch}.pkg"
        pkgbuild --root "$root" --scripts packaging/macos \
            --identifier com.leafai.machine --version "$version" \
            --install-location / --ownership recommended "$stage/machine.pkg"
        mv "$stage/machine.pkg" "$output"
        ;;
esac
printf 'Built %s\n' "$output"
 ;;
    pkg) version_pattern='^[0-9]+\.[0-9]+\.[0-9]+(\.[0-9]+)?

case "$format:$(uname -s)" in
    deb:Linux) os=linux; command -v dpkg-deb >/dev/null ;;
    pkg:Darwin) os=darwin; command -v pkgbuild >/dev/null ;;
    *) echo "Build deb on Linux and pkg on macOS" >&2; exit 1 ;;
esac

arch=$("$go" env GOHOSTARCH)
case "$arch" in
    amd64|arm64) ;;
    *) echo "Unsupported package architecture: $arch" >&2; exit 1 ;;
esac

mkdir -p dist
stage=$(mktemp -d "${TMPDIR:-/tmp}/machine-package.XXXXXXXX")
trap 'rm -rf "$stage"' EXIT
trap 'exit 1' HUP INT TERM
root="$stage/root"

if [ "$format" = deb ]; then
    prefix="$root/usr"
    share="$prefix/share/machine"
else
    prefix="$root/usr/local"
    share="$prefix/share/machine"
fi
mkdir -p "$prefix/bin" "$share"
CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" "$go" build -trimpath -o "$prefix/bin/machine" .
chmod 755 "$prefix/bin/machine"
install -m 755 packaging/machine-service "$prefix/bin/machine-service"
install -m 644 machine.example.yaml "$share/machine.example.yaml"
install -m 644 LICENSE "$share/LICENSE"

case "$format" in
    deb)
        mkdir -p "$root/DEBIAN" "$root/usr/lib/systemd/user"
        cat > "$root/DEBIAN/control" <<EOF
Package: machine
Version: $version
Section: utils
Priority: optional
Architecture: $arch
Maintainer: LeafAI <13597105+cloorc@users.noreply.github.com>
Homepage: https://github.com/LeafAI/machine
Depends: systemd, openssl, ca-certificates
Description: Authenticated shell MCP server
 Local MCP server running under an unprivileged user account.
EOF
        install -m 644 packaging/machine.service "$root/usr/lib/systemd/user/machine.service"
        install -m 755 packaging/debian/postinst "$root/DEBIAN/postinst"
        install -m 755 packaging/debian/prerm "$root/DEBIAN/prerm"
        output="dist/machine_${version}_${arch}.deb"
        dpkg-deb --root-owner-group --build "$root" "$stage/machine.deb"
        mv "$stage/machine.deb" "$output"
        ;;
    pkg)
        install -m 644 packaging/com.leafai.machine.plist "$share/com.leafai.machine.plist"
        output="dist/machine-${version}-${arch}.pkg"
        pkgbuild --root "$root" --scripts packaging/macos \
            --identifier com.leafai.machine --version "$version" \
            --install-location / --ownership recommended "$stage/machine.pkg"
        mv "$stage/machine.pkg" "$output"
        ;;
esac
printf 'Built %s\n' "$output"
 ;;
    *) echo "Expected deb or pkg" >&2; exit 1 ;;
esac
if ! printf '%s\n' "$version" | grep -Eq "$version_pattern"; then
    echo "Invalid VERSION for $format package: $version" >&2
    exit 1
fi

case "$format:$(uname -s)" in
    deb:Linux) os=linux; command -v dpkg-deb >/dev/null ;;
    pkg:Darwin) os=darwin; command -v pkgbuild >/dev/null ;;
    *) echo "Build deb on Linux and pkg on macOS" >&2; exit 1 ;;
esac

arch=$("$go" env GOHOSTARCH)
case "$arch" in
    amd64|arm64) ;;
    *) echo "Unsupported package architecture: $arch" >&2; exit 1 ;;
esac

mkdir -p dist
stage=$(mktemp -d "${TMPDIR:-/tmp}/machine-package.XXXXXXXX")
trap 'rm -rf "$stage"' EXIT
trap 'exit 1' HUP INT TERM
root="$stage/root"

if [ "$format" = deb ]; then
    prefix="$root/usr"
    share="$prefix/share/machine"
else
    prefix="$root/usr/local"
    share="$prefix/share/machine"
fi
mkdir -p "$prefix/bin" "$share"
CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" "$go" build -trimpath -o "$prefix/bin/machine" .
chmod 755 "$prefix/bin/machine"
install -m 755 packaging/machine-service "$prefix/bin/machine-service"
install -m 644 machine.example.yaml "$share/machine.example.yaml"
install -m 644 LICENSE "$share/LICENSE"

case "$format" in
    deb)
        mkdir -p "$root/DEBIAN" "$root/usr/lib/systemd/user"
        cat > "$root/DEBIAN/control" <<EOF
Package: machine
Version: $version
Section: utils
Priority: optional
Architecture: $arch
Maintainer: LeafAI <13597105+cloorc@users.noreply.github.com>
Homepage: https://github.com/LeafAI/machine
Depends: systemd, openssl, ca-certificates
Description: Authenticated shell MCP server
 Local MCP server running under an unprivileged user account.
EOF
        install -m 644 packaging/machine.service "$root/usr/lib/systemd/user/machine.service"
        install -m 755 packaging/debian/postinst "$root/DEBIAN/postinst"
        install -m 755 packaging/debian/prerm "$root/DEBIAN/prerm"
        output="dist/machine_${version}_${arch}.deb"
        dpkg-deb --root-owner-group --build "$root" "$stage/machine.deb"
        mv "$stage/machine.deb" "$output"
        ;;
    pkg)
        install -m 644 packaging/com.leafai.machine.plist "$share/com.leafai.machine.plist"
        output="dist/machine-${version}-${arch}.pkg"
        pkgbuild --root "$root" --scripts packaging/macos \
            --identifier com.leafai.machine --version "$version" \
            --install-location / --ownership recommended "$stage/machine.pkg"
        mv "$stage/machine.pkg" "$output"
        ;;
esac
printf 'Built %s\n' "$output"
