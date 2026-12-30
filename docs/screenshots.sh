#!/bin/sh
# Redraws the README's screenshots from made-up data. No account is read.
set -eu
cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
OMEGA_SCREENSHOTS=$tmp go test ./internal/tui -run '^TestScreenshots$' -count=1
GOBIN=$tmp go install github.com/charmbracelet/freeze@v0.2.2
mkdir -p docs/screenshots
for f in "$tmp"/*.ansi; do
	png=docs/screenshots/$(basename "$f" .ansi).png
	"$tmp/freeze" "$f" --language ansi --window --padding 20 --background "#16161e" \
		--font.size 13 --line-height 1.2 --output "$png" </dev/null
	sips --resampleWidth 2000 "$png" >/dev/null # macOS; keeps the files small
	chmod 644 "$png"
done
