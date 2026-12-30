#!/bin/sh
# Installs Omega, or updates it to the newest release:
#   curl -fsSL https://raw.githubusercontent.com/codexpert/omega/main/install.sh | sh
# It goes to ~/.local/bin, or to $OMEGA_BIN if that is set.
set -eu

fail() {
	echo "omega: $*" >&2
	exit 1
}

# Everything is in a function, so a download cut short runs nothing.
main() {
	from=https://github.com/codexpert/omega/releases/latest/download
	bin=${OMEGA_BIN:-$HOME/.local/bin}

	case $(uname -s) in
	Darwin) os=darwin ;;
	Linux) os=linux ;;
	*) fail "there is no ready-made version for $(uname -s)" ;;
	esac
	case $(uname -m) in
	arm64 | aarch64) arch=arm64 ;;
	x86_64 | amd64) arch=amd64 ;;
	*) fail "there is no ready-made version for $(uname -m)" ;;
	esac
	file=omega-$os-$arch.gz

	mkdir -p "$bin"
	tmp=$(mktemp -d "$bin/.omega-install-XXXXXX")
	trap 'rm -rf "$tmp"' EXIT
	trap 'exit 1' INT TERM

	echo "Downloading Omega for $os $arch"
	curl -fsSL --proto '=https' -o "$tmp/checksums.txt" "$from/checksums.txt" || fail "the download failed"
	curl -fsSL --proto '=https' -o "$tmp/$file" "$from/$file" || fail "the download failed"

	want=$(awk -v f="$file" '$2 == f { print $1 }' "$tmp/checksums.txt")
	if command -v sha256sum >/dev/null; then
		got=$(sha256sum "$tmp/$file")
	else
		got=$(shasum -a 256 "$tmp/$file")
	fi
	[ -n "$want" ] && [ "${got%% *}" = "$want" ] || fail "the download is damaged; nothing was installed"

	gunzip -c "$tmp/$file" >"$tmp/omega"
	chmod 755 "$tmp/omega"
	version=$("$tmp/omega" version) || fail "the program does not start on this computer; nothing was installed"
	mv -f "$tmp/omega" "$bin/omega"
	echo "Installed $version in $bin"

	case ":$PATH:" in
	*":$bin:"*) echo "Start it with: omega" ;;
	*)
		rc=.profile
		case ${SHELL:-} in
		*/zsh) rc=.zshrc ;;
		*/bash) rc=.bashrc ;;
		esac
		echo
		echo "To start it by typing omega, run this once and open a new terminal:"
		echo "  echo 'export PATH=\"$bin:\$PATH\"' >> ~/$rc"
		;;
	esac
}

main
