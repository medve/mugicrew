#!/bin/sh
# Compile the checked-out harness and prepare a content-pinned reviewer image.
set -eu
out=$1
source_dir=$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)
cd "$source_dir"
mkdir -p "$out/bin" "$out/image"
export CGO_ENABLED=0
go build -o "$out/bin/mugicrew" .
go test -c -o "$out/bin/parity.test" .
GOOS=linux GOARCH=arm64 go test -c -o "$out/image/parity-check" .
cp testdata/cutover/Dockerfile testdata/cutover/managed-settings.json "$out/image/"
fetch() {
  if [ -n "${CUTOVER_DOWNLOADS:-}" ] && [ -f "$CUTOVER_DOWNLOADS/$1" ]; then
    cp "$CUTOVER_DOWNLOADS/$1" "$out/$1"
  else
    curl -fLsS --max-time 240 "$2" -o "$out/$1"
  fi
}
fetch claude-linux.tgz https://registry.npmjs.org/@anthropic-ai/claude-code-linux-arm64/-/claude-code-linux-arm64-2.1.336.tgz
test "$(openssl dgst -sha512 -binary "$out/claude-linux.tgz" | openssl base64 -A)" = 'Q6BfaujTIPOl6t0eXECfe8t1UAfyJSjisXkp8RqcFClJYQAKew06whwch+/kdSyCOnYaCUUrOW8h8c5MibOIwQ=='
tar -xOf "$out/claude-linux.tgz" package/claude > "$out/image/claude"
fetch beads-linux.tar.gz https://github.com/gastownhall/beads/releases/download/v1.3.0/beads_1.3.0_linux_arm64.tar.gz
(cd "$out" && echo '4ce9446a68edc13202b76c84a47d66fb3dad2787b6464c9522a108faf9c1c608  beads-linux.tar.gz' | shasum -a 256 -c -)
tar -xOf "$out/beads-linux.tar.gz" ./bd > "$out/image/bd"
docker build --platform linux/arm64 -q --iidfile "$out/image-id" "$out/image"
