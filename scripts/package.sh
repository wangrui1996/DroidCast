#!/bin/sh
set -eu
os=${1:?}
arch=${2:?}
name=DroidCast-$os-$arch
mkdir -p /release /package/data "/tmp/staging/$name"
case "$os" in
 windows) test -f /package/droidcast.exe; sed 's/\r$//;s/$/\r/' /scripts/deploy/start.bat > /package/start.bat; archive=$name.zip ;;
 linux) cp /scripts/deploy/start.sh /package/start.sh; chmod +x /package/start.sh /package/droidcast /package/adb/adb; archive=$name.tar.gz ;;
 *) exit 1 ;;
esac
cp -a /package/. "/tmp/staging/$name/"
cd /tmp/staging
case "$os" in
 windows) zip -qr "/release/$archive" "$name" ;;
 linux) tar -czf "/release/$archive" "$name" ;;
esac
cd /release
sha256sum "$archive" > "$archive.sha256"
