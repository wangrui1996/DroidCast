#!/bin/sh
set -eu
os=${1:?}; arch=${2:?}; url=${3:-}; checksum=${4:-}
mkdir -p /output/adb
case "$os/$arch" in
 linux/arm64)
    test "$(dpkg --print-architecture)" = arm64
    apt-get update
    apt-get install -y --no-install-recommends adb
    mkdir -p /output/adb/lib /output/adb/licenses
    cp /usr/bin/adb /output/adb/adb
    ldd /usr/bin/adb > /tmp/adb-libs
    if grep -q 'not found' /tmp/adb-libs; then cat /tmp/adb-libs >&2; exit 1; fi
    awk '$2 == "=>" && $3 ~ /^\// {print $3}' /tmp/adb-libs | while read -r lib; do
        name=$(basename "$lib")
        case "$name" in libc.so.*|libm.so.*|libpthread.so.*|libdl.so.*|librt.so.*|libresolv.so.*|ld-linux*) continue;; esac
        cp -L "$lib" "/output/adb/lib/$name"
        dpkg-query -S "$lib" 2>/dev/null | cut -d: -f1 | while read -r pkg; do
            if [ -f "/usr/share/doc/$pkg/copyright" ]; then cp -L "/usr/share/doc/$pkg/copyright" "/output/adb/licenses/$pkg.txt"; fi
        done
    done
    cp -L /usr/share/doc/adb/copyright /output/adb/licenses/adb.txt
    LD_LIBRARY_PATH=/output/adb/lib /output/adb/adb version
    rm -rf /var/lib/apt/lists/*
    exit 0;;
 linux/amd64|windows/amd64) ;;
 *) echo "Unsupported platform: $os/$arch" >&2; exit 1;;
esac
curl -fL --retry 3 "$url" -o /tmp/adb.zip
if [ -n "$checksum" ]; then
    printf '%s  /tmp/adb.zip\n' "$checksum" | sha256sum -c -
else
    echo 'WARNING: ADB archive checksum not pinned' >&2
fi
unzip -q /tmp/adb.zip -d /tmp/adb-download
cp -a /tmp/adb-download/platform-tools/. /output/adb/
case "$os" in
 linux) chmod +x /output/adb/adb ;;
 windows) test -f /output/adb/adb.exe; test -f /output/adb/AdbWinApi.dll; test -f /output/adb/AdbWinUsbApi.dll ;;
esac
rm -rf /tmp/adb.zip /tmp/adb-download
