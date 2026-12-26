#!/bin/sh
# Replace the Libmpv.framework binary inside a built IPA with the
# mpv-master build (scripts/libmpv) whose libmpv render API defaults
# to gpu-next/libplacebo, which reshapes Dolby Vision Profile 5.
# The bundled mygo-player Libmpv (mpv 0.40) only has gl_video there.
# Usage: replace-libmpv-ios.sh <ipa> <Libmpv.xcframework dir>
set -eu
ipa="$1"
xcfw="$2"
bin=$(find "$xcfw" -path '*iphoneos*/Libmpv.framework/Libmpv' -type f | head -1)
test -n "$bin"
test "$(xcrun lipo -archs "$bin")" = arm64
# Fail loudly if this is not the gpu-next render build.
strings "$bin" | grep -q 'gpu-next'
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
unzip -q "$ipa" -d "$work"
app=$(ls -d "$work"/Payload/*.app)
test "$(ls -d "$work"/Payload/*.app | wc -l | tr -d ' ')" = 1
cp "$bin" "$app/Frameworks/Libmpv.framework/Libmpv"
chmod 755 "$app/Frameworks/Libmpv.framework/Libmpv"
xcrun vtool -show-build "$app/Frameworks/Libmpv.framework/Libmpv" | grep -E 'platform +IOS$'
codesign -dv "$app/Frameworks/Libmpv.framework/Libmpv" 2>&1 | grep -F 'code object is not signed at all'
rm -f "$ipa"
(cd "$work" && zip -qry "$ipa" Payload)
echo "Libmpv replaced in $ipa"
