# Shared LGPL libmpv dependency recipes. The platform entry points set their
# compiler environment and own the platform-specific mpv build and checks.

# Default empty arrays so scripts using `set -u` never fail on desktop hosts.
declare -p AUTOTOOLS_HOST_ARGS >/dev/null 2>&1 || AUTOTOOLS_HOST_ARGS=()
declare -p FFMPEG_CROSS_ARGS >/dev/null 2>&1 || FFMPEG_CROSS_ARGS=()

# Pinned upstream release versions (strictly LGPL-2.1+ / permissive).
ZLIB_VER="1.3.1"
FRIBIDI_VER="1.0.16"
FREETYPE_VER="2.13.3"
HARFBUZZ_VER="10.4.0"
LIBUNIBREAK_VER="6.1"
LIBASS_VER="0.17.3"
DAV1D_VER="1.5.1"
LCMS2_VER="2.17"
UCHARDET_VER="0.0.8"
ZIMG_VER="3.0.6"
LIBPLACEBO_VER="v7.387.0"
FFMPEG_VER="7.1.1"
MPV_VER="${MPV_VERSION:-0.40.0}"

fetch_tar() {
  local url="$1" dest="$2"
  if [[ -d "$dest" ]]; then
    return
  fi
  mkdir -p "$dest"
  echo "==> Downloading $url"
  if [[ "$LIBMPV_PLATFORM" == macos || "$LIBMPV_PLATFORM" == ios ]]; then
    curl -fL --retry 3 --retry-delay 2 "$url" | tar -x --strip-components=1 -C "$dest"
  else
    local archive="$LIBMPV_ARCHIVE_DIR/$(basename "$url")"
    curl -fL --retry 3 --retry-delay 2 -o "$archive" "$url"
    tar -xf "$archive" --strip-components=1 -C "$dest"
    rm -f "$archive"
  fi
}

install_static_meson() {
  local name="$1"
  shift
  local src="$SRC_DIR/$name" build="$MESON_BUILD_DIR/$name"
  if [[ "$LIBMPV_PLATFORM" == windows ]]; then
    src="$(cygpath -m "$src")"
  fi
  if [[ -n "${MESON_CROSS_FILE:-}" ]]; then
    set -- --cross-file "$MESON_CROSS_FILE" "$@"
  fi
  meson setup "$build" "$src" \
    --prefix="$MESON_PREFIX" --libdir=lib --buildtype=release --default-library=static "$@"
  ninja -C "$build" -j"$JOBS" install
}

install_static_autotools() {
  local name="$1"
  shift
  (
    cd "$SRC_DIR/$name"
    set -- --prefix="$PREFIX" --enable-static --disable-shared "$@"
    if [[ "${#AUTOTOOLS_HOST_ARGS[@]}" -gt 0 ]]; then
      set -- "${AUTOTOOLS_HOST_ARGS[@]}" "$@"
    fi
    ./configure "$@"
    make -j"$JOBS" install
  )
  if [[ "$LIBMPV_PLATFORM" == windows ]]; then
    normalize_pc_files
  fi
}

build_common_libraries() {
  local freetype_zlib=external placebo_opengl=enabled
  case "$LIBMPV_PLATFORM" in
    macos|ios|android) freetype_zlib=system ;;
    linux) placebo_opengl=disabled ;;
  esac

  # Debian mirrors the byte-identical upstream tarball. GitHub release downloads
  # can return HTTP 403 on hosted runners.
  fetch_tar "https://deb.debian.org/debian/pool/main/f/fribidi/fribidi_${FRIBIDI_VER}.orig.tar.xz" "$SRC_DIR/fribidi"
  install_static_meson fribidi -Ddocs=false -Dtests=false -Dbin=false

  fetch_tar "https://download.savannah.gnu.org/releases/freetype/freetype-${FREETYPE_VER}.tar.xz" "$SRC_DIR/freetype"
  # FreeType 2.13.3 omits get_option('bzip2') on its first dependency('bzip2')
  # lookup, allowing Meson's CMake fallback to link host libbz2.dll.a on Windows.
  sed "s/dependency('bzip2', required: false)/dependency('bzip2', required: get_option('bzip2'))/" \
    "$SRC_DIR/freetype/meson.build" > "$SRC_DIR/freetype/meson.build.tmp"
  mv "$SRC_DIR/freetype/meson.build.tmp" "$SRC_DIR/freetype/meson.build"
  grep -Fq "dependency('bzip2', required: get_option('bzip2'))" "$SRC_DIR/freetype/meson.build"
  install_static_meson freetype \
    -Dharfbuzz=disabled -Dpng=disabled -Dbrotli=disabled -Dbzip2=disabled -Dzlib="$freetype_zlib" -Dtests=disabled

  case "$LIBMPV_PLATFORM" in
    macos|ios) set -- -Dcoretext=enabled ;;
    linux|android) set -- ;;
    windows) set -- -Dgdi=enabled -Ddirectwrite=enabled ;;
  esac
  fetch_tar "https://github.com/harfbuzz/harfbuzz/releases/download/${HARFBUZZ_VER}/harfbuzz-${HARFBUZZ_VER}.tar.xz" "$SRC_DIR/harfbuzz"
  install_static_meson harfbuzz -Dfreetype=enabled "$@" \
    -Dglib=disabled -Dgobject=disabled -Dcairo=disabled -Dicu=disabled \
    -Dgraphite=disabled -Dgraphite2=disabled -Dtests=disabled -Ddocs=disabled -Dutilities=disabled

  fetch_tar "https://github.com/adah1972/libunibreak/releases/download/libunibreak_${LIBUNIBREAK_VER//./_}/libunibreak-${LIBUNIBREAK_VER}.tar.gz" "$SRC_DIR/libunibreak"
  install_static_autotools libunibreak --disable-dependency-tracking

  # Use each platform's system font discovery backend.
  case "$LIBMPV_PLATFORM" in
    macos|ios) set -- --enable-coretext --disable-fontconfig ;;
    linux) set -- --enable-fontconfig ;;
    android) set -- --disable-fontconfig --disable-coretext --disable-directwrite --disable-require-system-font-provider ;;
    windows) set -- --enable-directwrite --disable-fontconfig ;;
  esac
  fetch_tar "https://github.com/libass/libass/releases/download/${LIBASS_VER}/libass-${LIBASS_VER}.tar.xz" "$SRC_DIR/libass"
  install_static_autotools libass "$@" --disable-libpng --disable-asm

  fetch_tar "https://code.videolan.org/videolan/dav1d/-/archive/${DAV1D_VER}/dav1d-${DAV1D_VER}.tar.bz2" "$SRC_DIR/dav1d"
  install_static_meson dav1d -Denable_tools=false -Denable_tests=false -Denable_examples=false

  fetch_tar "https://github.com/mm2/Little-CMS/releases/download/lcms${LCMS2_VER}/lcms2-${LCMS2_VER}.tar.gz" "$SRC_DIR/lcms2"
  install_static_meson lcms2 -Djpeg=disabled -Dtiff=disabled -Dutils=false -Dtests=disabled

  # uchardet (MPL 1.1 / GPL 2+ / LGPL 2.1+ tri-licensed; used under LGPL-2.1+) —
  # automatic charset detection for non-UTF-8 external subtitles (GBK/GB18030/Big5/Shift-JIS).
  fetch_tar "https://www.freedesktop.org/software/uchardet/releases/uchardet-${UCHARDET_VER}.tar.xz" "$SRC_DIR/uchardet"
  awk '!/add_subdirectory\(test\)/ && !/add_subdirectory\(doc\)/' "$SRC_DIR/uchardet/CMakeLists.txt" > "$SRC_DIR/uchardet/CMakeLists.txt.tmp"
  mv "$SRC_DIR/uchardet/CMakeLists.txt.tmp" "$SRC_DIR/uchardet/CMakeLists.txt"
  local uchardet_src="$SRC_DIR/uchardet" uchardet_build="$MESON_BUILD_DIR/uchardet"
  local cmake_args=(
    -G Ninja
    -DCMAKE_POLICY_VERSION_MINIMUM=3.5
    -DCMAKE_BUILD_TYPE=Release
    -DCMAKE_INSTALL_PREFIX="$MESON_PREFIX"
    -DCMAKE_INSTALL_LIBDIR=lib
    -DCMAKE_C_COMPILER="$CC"
    -DCMAKE_CXX_COMPILER="$CXX"
    -DCMAKE_POSITION_INDEPENDENT_CODE=ON
    -DBUILD_SHARED_LIBS=OFF
    -DBUILD_STATIC=ON
    -DBUILD_BINARY=OFF
    -DTARGET_ARCHITECTURE="$ARCH"
  )
  if [[ "$LIBMPV_PLATFORM" == macos ]]; then
    cmake_args+=(
      -DCMAKE_OSX_ARCHITECTURES="$ARCH"
      -DCMAKE_OSX_DEPLOYMENT_TARGET="$MACOS_MIN"
    )
  elif [[ "$LIBMPV_PLATFORM" == ios ]]; then
    cmake_args+=(
      -DCMAKE_SYSTEM_NAME=iOS
      -DCMAKE_OSX_SYSROOT="$SDK_PATH"
      -DCMAKE_OSX_ARCHITECTURES="$ARCH"
      -DCMAKE_OSX_DEPLOYMENT_TARGET="$IOS_MIN"
    )
  elif [[ "$LIBMPV_PLATFORM" == android ]]; then
    cmake_args+=(
      -DCMAKE_TOOLCHAIN_FILE="$ANDROID_NDK_HOME/build/cmake/android.toolchain.cmake"
      -DANDROID_ABI="$ANDROID_ABI"
      -DANDROID_PLATFORM="android-$ANDROID_API"
    )
  elif [[ "$LIBMPV_PLATFORM" == windows ]]; then
    uchardet_src="$(cygpath -m "$uchardet_src")"
  fi
  cmake -S "$uchardet_src" -B "$uchardet_build" "${cmake_args[@]}"
  cmake --build "$uchardet_build" -j"$JOBS"
  cmake --install "$uchardet_build"
  if [[ ("$LIBMPV_PLATFORM" == macos || "$LIBMPV_PLATFORM" == ios || "$LIBMPV_PLATFORM" == android) && -f "$PREFIX/lib/pkgconfig/uchardet.pc" ]]; then
    awk '{gsub(/-lstdc\+\+/, "-lc++"); print}' "$PREFIX/lib/pkgconfig/uchardet.pc" > "$PREFIX/lib/pkgconfig/uchardet.pc.tmp"
    mv "$PREFIX/lib/pkgconfig/uchardet.pc.tmp" "$PREFIX/lib/pkgconfig/uchardet.pc"
  elif [[ "$LIBMPV_PLATFORM" == windows ]]; then
    normalize_pc_files
  fi
  pkg-config --static --cflags --libs uchardet

  # zimg (WTFPL) — high-quality SIMD scaling, colorspace conversion, and HDR/OSD blending.
  fetch_tar "https://github.com/sekrit-twc/zimg/archive/refs/tags/release-${ZIMG_VER}.tar.gz" "$SRC_DIR/zimg"
  # zimg 3.0.6 omits <exception> in zimg.cpp, which breaks recent libc++ (e.g.
  # MSYS2 CLANGARM64) where <memory>/<stdexcept> no longer transitively declare
  # std::exception_ptr / std::current_exception (fixed upstream in commit 67e06032).
  if ! grep -q '#include <exception>' "$SRC_DIR/zimg/src/zimg/api/zimg.cpp"; then
    awk 'NR==1 { print "#include <exception>" } { print }' \
      "$SRC_DIR/zimg/src/zimg/api/zimg.cpp" > "$SRC_DIR/zimg/src/zimg/api/zimg.cpp.tmp"
    mv "$SRC_DIR/zimg/src/zimg/api/zimg.cpp.tmp" "$SRC_DIR/zimg/src/zimg/api/zimg.cpp"
  fi
  # zimg tarball 无预生成 configure，autogen.sh 跑 autoreconf，
  # 需要 autoconf/automake(aclocal)/libtool（workflow 已装）。
  if [[ ! -x "$SRC_DIR/zimg/configure" ]]; then
    (
      cd "$SRC_DIR/zimg"
      ./autogen.sh
    )
  fi
  local zimg_stl="-lstdc++"
  set --
  if [[ "$LIBMPV_PLATFORM" == macos ]]; then
    zimg_stl="-lc++"
    set -- --host="${FFMPEG_ARCH/arm64/aarch64}-apple-darwin"
  elif [[ "$LIBMPV_PLATFORM" == ios || "$LIBMPV_PLATFORM" == android ]]; then
    zimg_stl="-lc++"
  elif [[ "$LIBMPV_PLATFORM" == windows && "$ARCH" == "aarch64" ]]; then
    zimg_stl="-lc++"
  fi
  install_static_autotools zimg "$@" \
    --disable-testapp --disable-example --disable-unit-test STL_LIBS="$zimg_stl"
  pkg-config --static --cflags --libs zimg

  # libplacebo requires its fast_float, glad, jinja, and markupsafe submodules.
  if [[ ! -d "$SRC_DIR/libplacebo" ]]; then
    git clone --depth 1 --branch "$LIBPLACEBO_VER" --recurse-submodules --shallow-submodules \
      https://code.videolan.org/videolan/libplacebo.git "$SRC_DIR/libplacebo"
  fi
  install_static_meson libplacebo \
    -Dopengl="$placebo_opengl" -Dvulkan=disabled -Dd3d11=disabled \
    -Dshaderc=disabled -Dglslang=disabled -Dlcms=enabled \
    -Ddemos=false -Dtests=false -Dbench=false -Dfuzz=false \
    -Dunwind=disabled -Dxxhash=disabled -Dlibdovi=disabled
}

# FFmpeg stays LGPL-2.1+ with no GPL, version3, or nonfree options.
build_ffmpeg() (
  local target_os="$1"
  shift
  local compiler=(--cc="$CC" --cxx="$CXX")
  local threads=(--enable-pic --enable-pthreads)
  if [[ "$LIBMPV_PLATFORM" == windows ]]; then
    compiler+=(--as="$CC" --ar="$AR" --ranlib="$RANLIB" --nm="$NM" --strip="$STRIP")
    threads=(--enable-w32threads --disable-pthreads)
  fi
  if [[ "${#FFMPEG_CROSS_ARGS[@]}" -gt 0 ]]; then
    compiler+=("${FFMPEG_CROSS_ARGS[@]}")
  fi
  fetch_tar "https://ffmpeg.org/releases/ffmpeg-${FFMPEG_VER}.tar.xz" "$SRC_DIR/ffmpeg"
  mkdir -p "$BUILD_DIR/ffmpeg"
  cd "$BUILD_DIR/ffmpeg"
  "$SRC_DIR/ffmpeg/configure" \
    --prefix="$MESON_PREFIX" --arch="$FFMPEG_ARCH" --target-os="$target_os" "${compiler[@]}" \
    --extra-cflags="$CFLAGS" --extra-ldflags="$LDFLAGS" \
    --pkg-config=pkg-config --pkg-config-flags="--static" \
    --enable-static --disable-shared "${threads[@]}" \
    --disable-programs --disable-doc --disable-debug --disable-autodetect \
    --enable-zlib "$@" --enable-libdav1d --enable-network
  make -j"$JOBS" install
)

fetch_mpv_source() {
  # NanPlayer: MPV_REF pins a master snapshot (0.43-dev) whose libmpv
  # render API defaults to the gpu-next/libplacebo renderer, which is
  # what reshapes Dolby Vision Profile 5 on iOS. Release tarballs
  # (<=0.42) only have the legacy gl_video renderer there.
  if [[ -n "${MPV_REF:-}" ]]; then
    fetch_tar "https://github.com/mpv-player/mpv/archive/${MPV_REF}.tar.gz" "$SRC_DIR/mpv"
  else
    fetch_tar "https://github.com/mpv-player/mpv/archive/refs/tags/v${MPV_VER}.tar.gz" "$SRC_DIR/mpv"
  fi
  # Backport upstream mpv commit 7a94ec57 ("vo_libmpv: use the VO_CAP of the
  # renderer backend instead of the VO"). render_backend_sw sets driver_caps=0
  # because it cannot rotate; passing ctx->vo->driver->caps (VO_CAP_ROTATE90)
  # swaps src_rc and aborts in mp_image_crop whenever video-rotate is 90/270.
  local vo_libmpv="$SRC_DIR/mpv/video/out/vo_libmpv.c"
  if grep -Fq "ctx->vo->driver->caps" "$vo_libmpv"; then
    sed "s/ctx->vo->driver->caps/ctx->renderer->driver_caps/g" "$vo_libmpv" > "${vo_libmpv}.tmp"
    mv "${vo_libmpv}.tmp" "$vo_libmpv"
  fi
  grep -Fq "ctx->renderer->driver_caps" "$vo_libmpv"
}

MPV_BASE_OPTIONS=(-Dgpl=false -Dlibmpv=true -Dcplayer=false -Dbuild-date=false -Dtests=false -Duchardet=enabled -Dzimg=enabled)
MPV_DISABLED_FEATURES=(
  -Dlua=disabled -Djavascript=disabled -Drubberband=disabled
  -Dvapoursynth=disabled -Dlibarchive=disabled -Dlibbluray=disabled -Dlibcurl=disabled
  -Ddvdnav=disabled -Dcdda=disabled -Djpeg=disabled
)
MPV_DOC_OPTIONS=(-Dhtml-build=disabled -Dmanpage-build=disabled -Dpdf-build=disabled)
