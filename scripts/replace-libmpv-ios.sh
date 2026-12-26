#!/bin/sh
# Replace the Libmpv.framework binary inside a built IPA with the
# mpv-master build (scripts/libmpv) whose libmpv render API defaults
# to gpu-next/libplacebo, which reshapes Dolby Vision Profile 5.
# The bundled mygo-player Libmpv (mpv 0.40) only has gl_video there.
# Usage: replace-libmpv-ios.sh <ipa> <Libmpv.xcframework dir>
set -eu
die() { echo "replace-libmpv-ios: ERROR: $*" >&2; exit 1; }
ipa="${1:-}"
xcfw="${2:-}"
[ -n "$ipa" ] && [ -n "$xcfw" ] || die "usage: replace-libmpv-ios.sh <ipa> <Libmpv.xcframework dir>"
[ -f "$ipa" ] || die "IPA not found: $ipa"
[ -e "$xcfw" ] || die "xcframework not found: $xcfw"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# Accept the xcframework dir, a parent dir holding it (the CI cache
# dir), or the .zip the build script emits. Cache restore layout has
# bitten before; normalize here instead of trusting the caller.
if [ -f "$xcfw" ]; then
  mkdir -p "$work/xcfw"
  unzip -q "$xcfw" -d "$work/xcfw" || die "unzip xcframework failed: $xcfw"
  xcfw="$work/xcfw"
elif [ ! -d "$xcfw/Libmpv.framework" ] && [ -d "$xcfw/Libmpv.xcframework" ]; then
  xcfw="$xcfw/Libmpv.xcframework"
elif [ -f "$xcfw/Libmpv.xcframework.zip" ] && [ ! -d "$xcfw/Libmpv.xcframework" ]; then
  unzip -q "$xcfw/Libmpv.xcframework.zip" -d "$work/xcfw" \
    || die "unzip cached xcframework failed"
  xcfw="$work/xcfw"
fi
echo "replace-libmpv-ios: xcframework tree under $xcfw:"
find "$xcfw" | head -100
# xcodebuild -create-xcframework names the device slice ios-arm64,
# never iphoneos (that is only the SDK name). Match every layout we
# have seen, device slices only, never the simulator.
bin=""
for pat in \
  '*/ios-arm64/Libmpv.framework/Libmpv' \
  '*/ios-arm64_*/Libmpv.framework/Libmpv' \
  '*iphoneos*/Libmpv.framework/Libmpv' \
  '*/Libmpv.framework/Libmpv'
do
  bin=$(find "$xcfw" -path "$pat" -type f ! -path '*simulator*' | head -1)
  [ -n "$bin" ] && break
done
if [ -z "$bin" ]; then
  echo "replace-libmpv-ios: find results under $xcfw:" >&2
  find "$xcfw" >&2
  die "no iphoneos Libmpv binary under $xcfw"
fi
echo "replace-libmpv-ios: using $bin"
archs=$(xcrun lipo -archs "$bin") || die "lipo failed on $bin"
[ "$archs" = arm64 ] || die "Libmpv archs '$archs', want arm64"
# Fail loudly if this is not the gpu-next render build. Write strings
# to a file first: piping into grep -q can SIGPIPE strings and, under
# pipefail, fail silently even on a match.
strings "$bin" > "$work/strings.txt" || die "strings failed on $bin"
grep -q 'gpu-next' "$work/strings.txt" \
  || die "Libmpv binary has no gpu-next renderer (wrong build?)"
unzip -q "$ipa" -d "$work/unzipped" || die "unzip failed: $ipa"
count=$(ls -d "$work"/unzipped/Payload/*.app 2>/dev/null | wc -l | tr -d ' ')
[ "$count" = 1 ] || die "expected 1 .app in IPA, found $count"
app=$(ls -d "$work"/unzipped/Payload/*.app)
dest="$app/Frameworks/Libmpv.framework/Libmpv"
[ -f "$dest" ] || die "no Libmpv.framework in app bundle: $dest"
cp "$bin" "$dest" || die "cp Libmpv into app failed"
chmod 755 "$dest"
build=$(xcrun vtool -show-build "$dest") || die "vtool failed on $dest"
echo "$build" | grep -Eq 'platform +IOS[[:space:]]*$' \
  || die "Libmpv platform is not IOS: $build"
# Unsigned is fine (user re-signs), and so is the linker's ad-hoc
# signature ld64 puts on arm64 binaries. Reject only a real identity.
sig=$(codesign -dv "$dest" 2>&1 || true)
case "$sig" in
  *'code object is not signed at all'*|*'Signature=adhoc'*|*linker-signed*)
    echo "replace-libmpv-ios: signature ok (unsigned/ad-hoc)" ;;
  *) die "Libmpv has unexpected signature: $sig" ;;
esac
rm -f "$ipa"
(cd "$work/unzipped" && zip -qry "$ipa" Payload) || die "rezip IPA failed"
unzip -tq "$ipa" >/dev/null || die "rezipped IPA failed unzip -t"
echo "Libmpv replaced in $ipa"
