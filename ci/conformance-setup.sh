#!/usr/bin/env bash
# Prepares the official WebAssembly 1.0 suite for `go test -tags conformance .` (linux/amd64).
# The spec is pinned by commit, which git verifies, and WABT by the SHA-256 of its release.
# Prints the folder; in GitHub Actions it is also exported as WASM_SPEC_JSON_DIR.
set -euo pipefail

# The last commit of the 1.0 suite: the next ones merge the 2.0 proposals. The tag wg-1.0 itself is
# written in an older syntax that wast2json no longer reads.
SPEC_COMMIT=f2b62c3067ac7e9e367296378621ccbd4fee79c1 # 2020-03-27
WABT_VERSION=1.0.42
WABT_SHA256=84895407a6bbb80e918f33b16b2fb2206021c150b6bc9ff6f761263a745ab131

OUT=${1:-${RUNNER_TEMP:-${TMPDIR:-/tmp}}/wasm-spec-json}
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

git -c init.defaultBranch=main init -q "$WORK/spec"
git -C "$WORK/spec" fetch -q --depth 1 https://github.com/WebAssembly/spec.git "$SPEC_COMMIT"
git -C "$WORK/spec" checkout -q FETCH_HEAD

curl -fsSL --retry 3 -o "$WORK/wabt.tar.gz" \
  "https://github.com/WebAssembly/wabt/releases/download/$WABT_VERSION/wabt-$WABT_VERSION-linux-x64.tar.gz"
echo "$WABT_SHA256  $WORK/wabt.tar.gz" | sha256sum -c - >&2
mkdir "$WORK/wabt"
tar xzf "$WORK/wabt.tar.gz" -C "$WORK/wabt" --strip-components=1

rm -rf "$OUT"
mkdir -p "$OUT"
for wast in "$WORK"/spec/test/core/*.wast; do
  "$WORK/wabt/bin/wast2json" --disable-mutable-globals --disable-saturating-float-to-int \
    --disable-sign-extension --disable-simd --disable-multi-value --disable-bulk-memory \
    --disable-reference-types -o "$OUT/$(basename "$wast" .wast).json" "$wast"
done
if [ -n "${GITHUB_ENV:-}" ]; then echo "WASM_SPEC_JSON_DIR=$OUT" >>"$GITHUB_ENV"; fi
echo "$OUT"
