#!/bin/sh
set -eu
cd "$(dirname "$0")/.."

XCODE_XCCONFIG_FILE="$PWD/scripts/ios-device.xcconfig" mygo build -platform ios

version=$(plutil -extract version raw mygo.json)
display_name=$(plutil -extract displayName raw mygo.json)
cd dist/ios-arm64
# mygo 按 mygo.json 的 name 生成 <slug>-<version>.ipa，改名后不写死旧名，
# 找到唯一的 ipa 后统一改名为 nanplayer-v<version>.ipa。
built_ipa=$(ls ./*.ipa)
test "$(printf '%s\n' "$built_ipa" | wc -l | tr -d ' ')" = 1
ipa="nanplayer-v$version.ipa"
if [ "$built_ipa" != "./$ipa" ]; then
    mv "$built_ipa" "$ipa"
fi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
unzip -q "$ipa" -d "$work"
app=$(ls -d "$work"/Payload/*.app)
test "$(ls -d "$work"/Payload/*.app | wc -l | tr -d ' ')" = 1
test "$(plutil -extract CFBundleDisplayName raw "$app/Info.plist")" = "$display_name"
test "$(plutil -extract CFBundleName raw "$app/Info.plist")" = "$display_name"
test "$(plutil -extract CFBundleIdentifier raw "$app/Info.plist")" = dev.arixbit.xiaomu
test "$(plutil -extract CFBundleShortVersionString raw "$app/Info.plist")" = "$version"
test -z "$(find "$app" \( -name '*.mobileprovision' -o -name _CodeSignature -o -name '*.entitlements' \) -print)"

executable=$(plutil -extract CFBundleExecutable raw "$app/Info.plist")
bridge="$app/Frameworks/Mobilempv.framework/Mobilempv"
for bin in "$app/$executable" "$bridge" "$app/Frameworks/Libmpv.framework/Libmpv"; do
    test "$(xcrun lipo -archs "$bin")" = arm64
    xcrun vtool -show-build "$bin" | grep -E 'platform +IOS$'
    codesign -dv "$bin" 2>&1 | grep -F 'code object is not signed at all'
done
otool -l "$bridge" | grep -F 'path @executable_path/Frameworks '
shasum -a 256 "$ipa" > SHA256SUMS
shasum -a 256 -c SHA256SUMS
