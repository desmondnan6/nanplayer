#!/usr/bin/env bash
# Vendored from arixbit/mygo-player v0.9.4 scripts/ (LGPL-2.1+ build
# recipes), with NanPlayer changes in build-libmpv-common.sh: libplacebo
# v7.387.0 + MPV_REF master snapshot for gpu-next render API (DV P5).
# Builds a self-contained, strictly LGPL-2.1-or-later Libmpv.xcframework.zip
# for iOS (iphoneos arm64 + iphonesimulator arm64, optional iphonesimulator x86_64)
# with zero non-system dynamic library dependencies.
#
# Usage:
#   ./scripts/build-libmpv-ios.sh [output-zip-path]
#
# Environment variables:
#   IOS_DEPLOYMENT_TARGET  Minimum iOS version (default: 16.0)
#   MPV_VERSION            Upstream mpv version without leading v (default: 0.40.0)
#   BUILD_SIM_X86_64       Set to 1 to include x86_64 in the simulator slice (default: 0)
#
# License guarantee:
#   - FFmpeg is configured WITHOUT --enable-gpl, --enable-version3, or --enable-nonfree.
#   - mpv is configured with -Dgpl=false.
#   - Only LGPL-2.1+, MIT, BSD, ISC, FTL, or Zlib static dependencies are linked.
#   - Dynamic framework packaging satisfies LGPL relinking requirements on iOS.
set -euo pipefail

OUT_ZIP_ARG="${1:-dist/Libmpv-ios-xcframework.zip}"
IOS_MIN="${IOS_DEPLOYMENT_TARGET:-16.0}"
BUILD_SIM_X86_64="${BUILD_SIM_X86_64:-0}"

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
mkdir -p "$(dirname "$OUT_ZIP_ARG")"
OUT_ZIP="$(cd "$(dirname "$OUT_ZIP_ARG")" && pwd)/$(basename "$OUT_ZIP_ARG")"

LIBMPV_PLATFORM=ios
source "$SCRIPT_DIR/build-libmpv-common.sh"

WORK_DIR="${WORK_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/mygo-libmpv-ios.XXXXXX")}"
SRC_DIR="$WORK_DIR/src"
JOBS="$(sysctl -n hw.ncpu)"
mkdir -p "$SRC_DIR" "$WORK_DIR/slices"

build_ios_slice() {
  local sdk="$1"       # iphoneos | iphonesimulator
  local arch="$2"      # arm64 | x86_64
  local slice_id="${sdk}-${arch}"
  local slice_dir="$WORK_DIR/slices/$slice_id"
  local build_dir="$slice_dir/build"
  local prefix="$slice_dir/prefix"

  echo "==> Building strictly LGPL 2.1+ libmpv $MPV_VER for iOS slice $slice_id (min iOS $IOS_MIN)"
  mkdir -p "$build_dir" "$prefix" "$slice_dir/bin"

  local sdk_path
  sdk_path="$(xcrun --sdk "$sdk" --show-sdk-path)"
  local cc_bin cxx_bin ar_bin ranlib_bin strip_bin nm_bin
  cc_bin="$(xcrun --sdk "$sdk" --find clang)"
  cxx_bin="$(xcrun --sdk "$sdk" --find clang++)"
  ar_bin="$(xcrun --sdk "$sdk" --find ar)"
  ranlib_bin="$(xcrun --sdk "$sdk" --find ranlib)"
  strip_bin="$(xcrun --sdk "$sdk" --find strip)"
  nm_bin="$(xcrun --sdk "$sdk" --find nm)"

  local target_triple min_flag cpu_family cpu_name ffmpeg_arch autotools_host
  if [[ "$sdk" == "iphoneos" ]]; then
    min_flag="-miphoneos-version-min=$IOS_MIN"
    target_triple="${arch}-apple-ios${IOS_MIN}"
  else
    min_flag="-mios-simulator-version-min=$IOS_MIN"
    target_triple="${arch}-apple-ios${IOS_MIN}-simulator"
  fi

  case "$arch" in
    arm64)
      cpu_family="aarch64"
      cpu_name="arm64"
      ffmpeg_arch="arm64"
      autotools_host="aarch64-apple-darwin"
      ;;
    x86_64)
      cpu_family="x86_64"
      cpu_name="x86_64"
      ffmpeg_arch="x86_64"
      autotools_host="x86_64-apple-darwin"
      ;;
    *)
      echo "Unsupported iOS arch: $arch" >&2
      exit 1
      ;;
  esac

  # Wrap clang/clang++ so Meson, CMake, Autotools, and FFmpeg always receive
  # the exact iOS SDK sysroot, target triple, and arch flags.
  cat > "$slice_dir/bin/cc-wrapper" <<EOF
#!/usr/bin/env bash
exec "$cc_bin" -arch "$arch" -isysroot "$sdk_path" $min_flag -target "$target_triple" "\$@"
EOF
  cat > "$slice_dir/bin/cxx-wrapper" <<EOF
#!/usr/bin/env bash
exec "$cxx_bin" -arch "$arch" -isysroot "$sdk_path" $min_flag -target "$target_triple" "\$@"
EOF
  cat > "$slice_dir/bin/pkg-config-static" <<'EOF'
#!/usr/bin/env bash
for arg in "$@"; do
  case "$arg" in
    --libs|--libs-only-l|--libs-only-L|--libs-only-other)
      exec pkg-config --static "$@"
      ;;
  esac
done
exec pkg-config "$@"
EOF
  chmod +x "$slice_dir/bin/cc-wrapper" "$slice_dir/bin/cxx-wrapper" "$slice_dir/bin/pkg-config-static"

  local cross_file="$build_dir/ios-cross.ini"
  cat > "$cross_file" <<EOF
[binaries]
c = '$slice_dir/bin/cc-wrapper'
cpp = '$slice_dir/bin/cxx-wrapper'
objc = '$slice_dir/bin/cc-wrapper'
ar = '$ar_bin'
strip = '$strip_bin'
pkg-config = 'pkg-config'

[properties]
needs_exe_wrapper = true

[built-in options]
c_args = ['-O2', '-fPIC', '-I$prefix/include']
cpp_args = ['-O2', '-fPIC', '-I$prefix/include']
objc_args = ['-O2', '-fPIC', '-I$prefix/include']
c_link_args = ['-L$prefix/lib']
cpp_link_args = ['-L$prefix/lib']

[host_machine]
system = 'darwin'
subsystem = 'ios'
cpu_family = '$cpu_family'
cpu = '$cpu_name'
endian = 'little'
EOF

  local mpv_cross_file="$build_dir/mpv-ios-cross.ini"
  sed "s|pkg-config = 'pkg-config'|pkg-config = '$slice_dir/bin/pkg-config-static'|" "$cross_file" > "$mpv_cross_file"

  (
    export ARCH="$arch"
    export FFMPEG_ARCH="$ffmpeg_arch"
    export SDK_PATH="$sdk_path"
    export BUILD_DIR="$build_dir"
    export PREFIX="$prefix"
    export MESON_BUILD_DIR="$build_dir"
    export MESON_PREFIX="$prefix"
    export MESON_CROSS_FILE="$cross_file"
    export CC="$slice_dir/bin/cc-wrapper"
    export CXX="$slice_dir/bin/cxx-wrapper"
    export AR="$ar_bin"
    export RANLIB="$ranlib_bin"
    export STRIP="$strip_bin"
    export NM="$nm_bin"
    export CFLAGS="-O2 -fPIC -I$prefix/include"
    export CXXFLAGS="$CFLAGS"
    export OBJCFLAGS="$CFLAGS"
    export LDFLAGS="-L$prefix/lib"
    export PKG_CONFIG_LIBDIR="$prefix/lib/pkgconfig"
    export PKG_CONFIG_PATH=""
    AUTOTOOLS_HOST_ARGS=(--host="$autotools_host")
    FFMPEG_CROSS_ARGS=(--enable-cross-compile --sysroot="$sdk_path" --ar="$ar_bin" --ranlib="$ranlib_bin" --nm="$nm_bin" --strip="$strip_bin")

    # Copy shared sources per slice for autotools in-tree builds (libass, zimg, libunibreak).
    local slice_src="$slice_dir/src"
    mkdir -p "$slice_src"
    SRC_DIR="$slice_src"

    build_common_libraries

    # FFmpeg's AudioToolbox device enumerator uses macOS-only CoreAudio APIs.
    build_ffmpeg darwin --disable-avdevice --enable-bzlib --enable-iconv \
      --enable-videotoolbox --enable-audiotoolbox --enable-securetransport

    fetch_mpv_source
    # mpv's Darwin SDK probe otherwise passes the macOS sysroot to the linker.
    export MACOS_SDK="$sdk_path"
    MACOS_SDK_VERSION="$(xcrun --sdk "$sdk" --show-sdk-version)"
    export MACOS_SDK_VERSION
    meson setup "$build_dir/mpv" "$SRC_DIR/mpv" \
      --cross-file "$mpv_cross_file" \
      --prefix="$prefix" --libdir=lib --buildtype=release \
      --default-library=shared \
      "${MPV_BASE_OPTIONS[@]}" \
      -Dgl=enabled \
      -Dios-gl=enabled \
      -Dplain-gl=enabled \
      -Dvideotoolbox-gl=disabled \
      -Dvideotoolbox-pl=disabled \
      -Daudiounit=enabled \
      -Davfoundation=disabled \
      -Dcoreaudio=disabled \
      -Dcocoa=disabled \
      -Dswift-build=disabled \
      -Dmacos-cocoa-cb=disabled \
      -Dmacos-media-player=disabled \
      -Dmacos-touchbar=disabled \
      -Dvulkan=disabled \
      -Diconv=enabled \
      -Dzlib=enabled \
      -Dcplugins=disabled \
      -Dlibavdevice=disabled \
      "${MPV_DISABLED_FEATURES[@]}" \
      -Dlcms2=enabled \
      "${MPV_DOC_OPTIONS[@]}" \
      -Dc_link_args="['-Wl,-dead_strip','-lc++','-framework','AVFoundation','-framework','AudioToolbox','-framework','CoreFoundation','-framework','CoreGraphics','-framework','CoreMedia','-framework','CoreText','-framework','CoreVideo','-framework','Foundation','-framework','IOSurface','-framework','OpenGLES','-framework','QuartzCore','-framework','Security','-framework','UIKit','-framework','VideoToolbox']"
    ninja -C "$build_dir/mpv" -j"$JOBS" install
  )

  local built_dylib
  built_dylib="$(find "$prefix/lib" -maxdepth 1 -name 'libmpv*.dylib' -type f | head -n 1)"
  if [[ -z "$built_dylib" ]]; then
    echo "ERROR: libmpv dylib not found for $slice_id in $prefix/lib" >&2
    exit 1
  fi

  cp "$built_dylib" "$slice_dir/Libmpv"
  chmod 755 "$slice_dir/Libmpv"
  install_name_tool -id "@rpath/Libmpv.framework/Libmpv" "$slice_dir/Libmpv"
  strip -x "$slice_dir/Libmpv"

  echo "==> Verifying $slice_id dynamic dependencies:"
  otool -L "$slice_dir/Libmpv"
  local bad_deps
  bad_deps="$(otool -L "$slice_dir/Libmpv" | tail -n +2 | awk '{print $1}' | grep -vE '^(/usr/lib/|/System/Library/Frameworks/|@rpath/Libmpv\.framework/Libmpv$)' || true)"
  if [[ -n "$bad_deps" ]]; then
    echo "ERROR: non-system dynamic dependencies detected in $slice_id:" >&2
    echo "$bad_deps" >&2
    exit 1
  fi

  echo "==> Verifying $slice_id exported symbols:"
  local exports
  exports="$(nm -gU "$slice_dir/Libmpv")"
  for sym in _mpv_create _mpv_initialize _mpv_command _mpv_render_context_create _mpv_render_context_render _mpv_terminate_destroy; do
    if ! grep -q " T ${sym}$" <<< "$exports"; then
      echo "ERROR: missing required exported symbol ${sym} in $slice_id" >&2
      exit 1
    fi
  done
}

package_framework() {
  local fw_dir="$1"
  local binary_src="$2"
  local headers_src="$3"
  local platform_name="$4" # iPhoneOS | iPhoneSimulator

  rm -rf "$fw_dir"
  mkdir -p "$fw_dir/Headers/mpv" "$fw_dir/Modules"
  cp "$binary_src" "$fw_dir/Libmpv"
  chmod 755 "$fw_dir/Libmpv"
  cp "$headers_src"/mpv/*.h "$fw_dir/Headers/mpv/"

  cat > "$fw_dir/Modules/module.modulemap" <<'EOF'
framework module Libmpv {
    header "mpv/client.h"
    header "mpv/render.h"
    header "mpv/render_gl.h"
    header "mpv/stream_cb.h"
    export *
}
EOF

  cat > "$fw_dir/Info.plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>CFBundleDevelopmentRegion</key>
    <string>en</string>
    <key>CFBundleExecutable</key>
    <string>Libmpv</string>
    <key>CFBundleIdentifier</key>
    <string>com.github.arixbit.mygo-player.Libmpv</string>
    <key>CFBundleInfoDictionaryVersion</key>
    <string>6.0</string>
    <key>CFBundleName</key>
    <string>Libmpv</string>
    <key>CFBundlePackageType</key>
    <string>FMWK</string>
    <key>CFBundleShortVersionString</key>
    <string>${MPV_VER}</string>
    <key>CFBundleVersion</key>
    <string>${MPV_VER}</string>
    <key>MinimumOSVersion</key>
    <string>${IOS_MIN}</string>
    <key>CFBundleSupportedPlatforms</key>
    <array>
        <string>${platform_name}</string>
    </array>
</dict>
</plist>
EOF
}

build_ios_slice iphoneos arm64
# NanPlayer CI only ships device IPAs; IOS_DEVICE_ONLY=1 skips the
# simulator slice (half the compile time).
if [[ "${IOS_DEVICE_ONLY:-0}" != "1" ]]; then
build_ios_slice iphonesimulator arm64
fi

SIM_BIN="${WORK_DIR}/slices/iphonesimulator-arm64/Libmpv"
if [[ "$BUILD_SIM_X86_64" == "1" ]]; then
  build_ios_slice iphonesimulator x86_64
  SIM_BIN="$WORK_DIR/slices/Libmpv-sim-universal"
  lipo -create \
    "$WORK_DIR/slices/iphonesimulator-arm64/Libmpv" \
    "$WORK_DIR/slices/iphonesimulator-x86_64/Libmpv" \
    -output "$SIM_BIN"
fi

FW_IOS="$WORK_DIR/frameworks/iphoneos/Libmpv.framework"
FW_SIM="$WORK_DIR/frameworks/iphonesimulator/Libmpv.framework"
package_framework "$FW_IOS" "$WORK_DIR/slices/iphoneos-arm64/Libmpv" "$WORK_DIR/slices/iphoneos-arm64/prefix/include" "iPhoneOS"

XCFRAMEWORK="$WORK_DIR/Libmpv.xcframework"
rm -rf "$XCFRAMEWORK"
if [[ "${IOS_DEVICE_ONLY:-0}" == "1" ]]; then
  xcodebuild -create-xcframework \
    -framework "$FW_IOS" \
    -output "$XCFRAMEWORK"
else
  package_framework "$FW_SIM" "$SIM_BIN" "$WORK_DIR/slices/iphonesimulator-arm64/prefix/include" "iPhoneSimulator"
  xcodebuild -create-xcframework \
    -framework "$FW_IOS" \
    -framework "$FW_SIM" \
    -output "$XCFRAMEWORK"
fi

rm -f "$OUT_ZIP"
ditto -c -k --sequesterRsrc --keepParent "$XCFRAMEWORK" "$OUT_ZIP"

echo "==> SHA-256 (SwiftPM checksum):"
shasum -a 256 "$OUT_ZIP"
echo "==> Done: $OUT_ZIP"
