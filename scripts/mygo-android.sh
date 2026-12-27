#!/bin/sh
set -eu

cd "$(dirname "$0")/.."
project_dir=$PWD
go mod download github.com/egoist/mygo github.com/arixbit/mygo-player
mygo_dir=$(go list -m -f '{{.Dir}}' github.com/egoist/mygo)
player_dir=$(go list -m -f '{{.Dir}}' github.com/arixbit/mygo-player)
toolchain=$(go env GOVERSION)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# Patch a temporary copy of the pinned CLI and Android renderer.
cp -R "$mygo_dir" "$work/source"
chmod -R u+w "$work/source"
(
    cd "$work/source"
    patch -fs cmd/mygo/android.go < "$project_dir/scripts/mygo-android.patch"
    # Tap on a text field only focuses it (menu is long-press only) and
    # re-raises a dismissed keyboard on the already-focused field.
    patch -fs -p1 < "$project_dir/scripts/mygo-touch-menu.patch"
    GOTOOLCHAIN="$toolchain" go build -o "$work/mygo" ./cmd/mygo
)

# Gradle requires a writable native project. Leave the module cache read-only.
cp -R "$player_dir" "$work/player"
chmod -R u+w "$work/player"
# Keep range reads active after seeks and start them sooner on slow streams.
patch -fs -d "$work/player" -p1 < "$project_dir/scripts/mygo-player-range.patch"
# Intercept the nanplayer-renderer extra option (iOS renderer
# selection); Android ignores the name but must not pass it to mpv.
patch -fs -d "$work/player" -p1 < "$project_dir/scripts/mygo-player-renderer.patch"

# Build against the temporary copies without editing go.mod or go.sum.
cp go.mod "$work/app.mod"
cp go.sum "$work/app.sum"
go mod edit -modfile="$work/app.mod" -replace="github.com/egoist/mygo=$work/source" \
    -replace="github.com/arixbit/mygo-player=$work/player"
GOFLAGS="${GOFLAGS:+$GOFLAGS }-modfile=$work/app.mod" "$work/mygo" "$@"
