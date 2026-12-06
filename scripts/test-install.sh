#!/usr/bin/env sh

set -eu

repo_root="$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)"
test_root="$(mktemp -d)"
trap 'rm -rf "$test_root"' 0 1 2 15

fake_bin="$test_root/bin"
install_dir="$test_root/install"
mkdir -p "$fake_bin" "$install_dir"

cat > "$fake_bin/curl" <<'EOF'
#!/usr/bin/env sh
set -eu
output=""
url=""
write_format=""
while [ "$#" -gt 0 ]; do
    case "$1" in
        -o)
            output="$2"
            shift 2
            ;;
        --proto|--tlsv1.2)
            if [ "$1" = "--proto" ]; then shift 2; else shift; fi
            ;;
        -w)
            write_format="$2"
            shift 2
            ;;
        -*) shift ;;
        *) url="$1"; shift ;;
    esac
done
case "$url:$write_format" in
    */releases/latest:*url_effective*)
        printf 'https://github.com/lznauy/NekoCode/releases/tag/vtest'
        exit 0
        ;;
esac
if [ -z "$output" ]; then
    exit 2
fi
case "$url" in
    */SHA256SUMS)
        [ "${MOCK_SUMS_AVAILABLE:-true}" = "true" ] || exit 22
        for platform in linux-amd64 linux-arm64 darwin-amd64 darwin-arm64; do
            printf '%s  nekocode-tui-%s\n' "$MOCK_CHECKSUM" "$platform"
        done > "$output"
        ;;
    *)
        if [ "${MOCK_EMPTY_BINARY:-false}" = true ]; then : > "$output"
        else printf 'test binary\n' > "$output"; fi
        ;;
esac
EOF
chmod +x "$fake_bin/curl"

payload="$test_root/payload"
printf 'test binary\n' > "$payload"
# SHA-256 of the fixed fixture, also used on macOS hosts without sha256sum.
checksum="1da6188a2ee4d0fc5f3c431260b0931dbd62ef8e9581e1492cf3548bab06d7ac"

# Explicit empty options must fail before the default destination is touched.
mkdir -p "$test_root/home"
for option in --dir --version; do
    if HOME="$test_root/home" PATH="$fake_bin:$PATH" MOCK_CHECKSUM="$checksum" \
        sh "$repo_root/scripts/install.sh" "$option" '' >/dev/null 2>&1; then
        echo "installer accepted empty $option" >&2
        exit 1
    fi
done
[ ! -e "$test_root/home/.local/bin/nekocode-tui" ]

PATH="$fake_bin:$PATH" MOCK_CHECKSUM="$checksum" \
    sh "$repo_root/scripts/install.sh" --version vtest --dir "$install_dir" >/dev/null

cmp "$payload" "$install_dir/nekocode-tui"

latest_dir="$test_root/latest"
mkdir -p "$latest_dir"
PATH="$fake_bin:$PATH" MOCK_CHECKSUM="$checksum" \
    sh "$repo_root/scripts/install.sh" --dir "$latest_dir" >/dev/null
cmp "$payload" "$latest_dir/nekocode-tui"

expected="$test_root/expected"
printf 'existing binary\n' > "$expected"

unsupported_dir="$test_root/unsupported"
mkdir -p "$unsupported_dir"
printf 'existing binary\n' > "$unsupported_dir/nekocode-tui"
if PATH="$fake_bin:$PATH" MOCK_CHECKSUM="$checksum" MOCK_SUMS_AVAILABLE=false \
    sh "$repo_root/scripts/install.sh" --version vtest --dir "$unsupported_dir" >/dev/null 2>&1; then
    echo "release without a trusted checksum unexpectedly succeeded" >&2
    exit 1
fi
cmp "$expected" "$unsupported_dir/nekocode-tui"

pinned_dir="$test_root/pinned"
mkdir -p "$pinned_dir"
printf 'existing binary\n' > "$pinned_dir/nekocode-tui"
if PATH="$fake_bin:$PATH" MOCK_CHECKSUM="$checksum" \
    sh "$repo_root/scripts/install.sh" --version v0.4.2 --dir "$pinned_dir" >/dev/null 2>&1; then
    echo "remote checksum unexpectedly overrode the pinned v0.4.2 checksum" >&2
    exit 1
fi
cmp "$expected" "$pinned_dir/nekocode-tui"

printf 'existing binary\n' > "$install_dir/nekocode-tui"
if PATH="$fake_bin:$PATH" MOCK_CHECKSUM="0000000000000000000000000000000000000000000000000000000000000000" \
    sh "$repo_root/scripts/install.sh" --version vtest --dir "$install_dir" >/dev/null 2>&1; then
    echo "checksum mismatch unexpectedly succeeded" >&2
    exit 1
fi

cmp "$expected" "$install_dir/nekocode-tui"

failures=0
occupied_dir="$test_root/occupied"
mkdir -p "$occupied_dir/nekocode-tui"
if PATH="$fake_bin:$PATH" MOCK_CHECKSUM="$checksum" \
    sh "$repo_root/scripts/install.sh" --version vtest --dir "$occupied_dir" >/dev/null 2>&1 ||
    [ -n "$(ls -A "$occupied_dir/nekocode-tui")" ]; then
    echo "installer accepted a directory as the destination binary" >&2
    failures=1
fi

empty_checksum="e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
if PATH="$fake_bin:$PATH" MOCK_CHECKSUM="$empty_checksum" MOCK_EMPTY_BINARY=true \
    sh "$repo_root/scripts/install.sh" --version vtest --dir "$install_dir" >/dev/null 2>&1 ||
    ! cmp -s "$expected" "$install_dir/nekocode-tui"; then
    echo "empty release artifact replaced a working binary" >&2
    failures=1
fi

special_dir="$test_root/path with spaces\and backslash"
if ! PATH="$fake_bin:$PATH" MOCK_CHECKSUM="$checksum" \
    sh "$repo_root/scripts/install.sh" --version vtest --dir "$special_dir" >/dev/null 2>&1 ||
    ! cmp -s "$payload" "$special_dir/nekocode-tui"; then
    echo "valid artifact could not be installed in a path containing a backslash" >&2
    failures=1
fi
[ "$failures" -eq 0 ]

echo "installer tests passed"
