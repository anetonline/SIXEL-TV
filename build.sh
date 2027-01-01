#!/bin/bash
# Builds every version of sixeldoor and its Windows setup program into out/.
#
# Needs:
#   Go 1.21 or newer         Linux and Windows 10/11 builds
#   Go 1.20.14               Windows 7/8 builds (the last Go that runs there)
#   mingw-w64                the C compiler for Windows
#   zig                      the C compiler for a Linux build that runs on any
#                            distro:  pip install ziglang
#
# Go 1.20.14 is fetched by itself if your Go can reach proxy.golang.org.
# Otherwise point GO120 at one:  GO120=/opt/go1.20.14/bin/go ./build.sh
#
# OpenDoors is C, so unlike v2.0 these builds use cgo.
set -e
cd "$(dirname "$0")"
GO=${GO:-go}
ZIG=${ZIG:-python3 -m ziglang}
mkdir -p out
export CGO_ENABLED=1

go120() { if [ -n "$GO120" ]; then GOTOOLCHAIN=local "$GO120" "$@"; else GOTOOLCHAIN=go1.20.14 "$GO" "$@"; fi; }

echo "== Linux 64-bit"
CC="$ZIG cc -target x86_64-linux-musl" GOOS=linux GOARCH=amd64 \
    "$GO" build -trimpath -tags netgo,osusergo -ldflags '-s -w -linkmode external -extldflags "-static"' -o out/sixeldoor-linux-x64 .

win() { # name arch compiler builder
    echo "== Windows $1"
    CC=$3 GOOS=windows GOARCH=$2 $4 build -trimpath -ldflags '-s -w -extldflags "-static"' -o "out/sixeldoor-$1.exe" .
    CGO_ENABLED=0 GOOS=windows GOARCH=$2 $4 build -trimpath -ldflags '-s -w' -o "out/sixeldoor-setup-$1.exe" ./cmd/setup/
}
win win64 amd64 x86_64-w64-mingw32-gcc "$GO"
win win32 386 i686-w64-mingw32-gcc "$GO"
win win7-x64 amd64 x86_64-w64-mingw32-gcc go120
win win7-x32 386 i686-w64-mingw32-gcc go120
ls -l out
