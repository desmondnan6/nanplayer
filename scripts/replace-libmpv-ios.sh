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
[ -d "$xcfw" ] || die "xcframework not found: $xcfw"
bin=$(find "$xcfw" -path '*iphoneos*/Libmpv.framework/Libmpv' -type f | head -1)
[ -n "$bin" ] || die "no iphoneos Libmpv binary under $xcfw"
echo "replace-libmpv-ios: using $bin"
archs=$(xcrun lipo -archs "$bin") || die "lipo failed on $bin"
[ "$archs" = arm64 ] || die "Libmpv archs '$archs', want arm64"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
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
