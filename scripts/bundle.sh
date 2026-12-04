#!/bin/sh
# Builds dist/gojacket-test-bundle.zip: gojacket.exe, the test app and the
# integration test script. Unzip on a Windows machine with a Java 11+ runtime
# and run test.ps1 from an elevated PowerShell.
set -eu

root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"

version=$(git describe --tags --always --dirty 2>/dev/null || echo dev)
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT

GOOS=windows GOARCH=amd64 go build -trimpath \
	-ldflags "-s -w -X main.version=$version" \
	-o "$stage/gojacket.exe" ./cmd/gojacket

classes="$stage/classes"
mkdir -p "$classes"
javac --release 11 -d "$classes" testdata/hook/Hook.java
jar --create --file "$stage/hook.jar" --main-class Hook -C "$classes" .

cp scripts/test.ps1 "$stage/test.ps1"

mkdir -p dist
rm -f dist/gojacket-test-bundle.zip
(cd "$stage" && zip -q "$root/dist/gojacket-test-bundle.zip" gojacket.exe hook.jar test.ps1)
echo "dist/gojacket-test-bundle.zip ($version)"
