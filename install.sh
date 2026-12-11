#!/bin/sh
# Installs the aws-use release binary for this OS/architecture, verified
# against the release's checksums.txt and, when gh is installed and logged in,
# against the release's build provenance attestation.
#
#   curl -fsSL https://raw.githubusercontent.com/dbaggott/aws-use/main/install.sh | sh
#
# Environment:
#   AWS_USE_VERSION  release tag to install, e.g. v0.1.6 (default: latest)
#   PREFIX           installs to $PREFIX/bin (default: ~/.local, or /usr/local under sudo)
#
# POSIX sh: Ubuntu runs this under dash.
set -eu

repo=dbaggott/aws-use

die() {
	echo "aws-use install: $*" >&2
	exit 1
}

sha256() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | awk '{print $1}'
	elif command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$1" | awk '{print $1}'
	else
		die "need sha256sum or shasum to verify the download"
	fi
}

# Checks $1, the downloaded asset, against the build provenance attestation
# the release workflow made for it. A failed check ends the install. Without a
# usable gh it warns and goes on, since checksums.txt still guards against a
# corrupt download.
verify_provenance() {
	if ! command -v gh >/dev/null 2>&1; then
		provenance_unverified "gh is not installed"
		return
	fi
	# Older gh lacks `attestation` or --source-ref and exits 1 on them, the
	# same code as a failed verification, so probe for the flag first.
	help=$(gh attestation verify --help 2>/dev/null) || help=
	case "$help" in
	*--source-ref*) ;;
	*)
		gh_version=$(gh --version 2>/dev/null | head -n 1) || gh_version=
		provenance_unverified "${gh_version:-this gh} is too old to verify with --source-ref"
		return
		;;
	esac

	# --repo takes no host, so gh would ask GH_HOST's host, which may be a
	# GitHub Enterprise one, instead of github.com, where the release lives.
	# With GH_HOST set, gh skips its own login check and would verify without
	# a token, under the unauthenticated rate limit, so check the login here.
	if ! GH_HOST=github.com gh auth token >/dev/null 2>&1; then
		provenance_unverified "gh is not logged in to github.com"
		return
	fi
	status=0
	GH_HOST=github.com gh attestation verify "$1" --repo "$repo" \
		--signer-workflow "$repo/.github/workflows/release.yml" \
		--source-ref refs/heads/main >"$tmp/provenance.log" 2>&1 || status=$?
	case "$status" in
	0) echo "Verified build provenance for $asset ($tag)." ;;
	4) provenance_unverified "gh is not logged in to github.com" ;;
	*)
		# A rejected token (HTTP 401) can't be caused by an attacker short of
		# breaking TLS, so it warns like not being logged in. Every other
		# failure, rate limits and outages included, stops the install.
		if grep -q '^Error: HTTP 401' "$tmp/provenance.log"; then
			provenance_unverified "gh's token was rejected (HTTP 401); check GH_TOKEN, GITHUB_TOKEN or gh auth status --hostname github.com"
			return
		fi
		cat "$tmp/provenance.log" >&2
		die "provenance verification failed for $asset ($tag); gh's output is above"
		;;
	esac
}

provenance_unverified() {
	cat >&2 <<EOF
Provenance not verified: $1. To check it by hand, download
$base/$asset and run:
  GH_HOST=github.com gh attestation verify $asset --repo $repo \\
    --signer-workflow $repo/.github/workflows/release.yml \\
    --source-ref refs/heads/main
EOF
}

# Everything runs from main, called on the last line, so a download cut off
# mid-script executes nothing.
main() {
	command -v curl >/dev/null 2>&1 || die "curl is required"

	case "$(uname -s)" in
	Linux) os=linux ;;
	Darwin) os=darwin ;;
	*) die "unsupported OS: $(uname -s) (releases cover Linux and macOS)" ;;
	esac
	case "$(uname -m)" in
	x86_64 | amd64) arch=amd64 ;;
	aarch64 | arm64) arch=arm64 ;;
	*) die "unsupported architecture: $(uname -m) (releases cover amd64 and arm64)" ;;
	esac

	# "latest" is resolved to a tag once, so the tarball and checksums.txt
	# come from the same release even if one is published mid-install.
	version=${AWS_USE_VERSION:-latest}
	case "$version" in
	latest)
		url=$(curl -fsSL --retry 3 -o /dev/null -w '%{url_effective}' \
			"https://github.com/$repo/releases/latest") ||
			die "could not reach https://github.com/$repo/releases/latest"
		tag=${url##*/}
		case "$tag" in v*) ;; *) die "could not resolve the latest release (got $url)" ;; esac
		;;
	v*) tag=$version ;;
	*) tag=v$version ;;
	esac
	base="https://github.com/$repo/releases/download/$tag"

	# Under sudo, HOME is root's, so ~/.local would be root's too.
	if [ -n "${SUDO_USER:-}" ]; then default_prefix=/usr/local; else default_prefix=$HOME/.local; fi
	prefix=${PREFIX:-$default_prefix}
	bindir="${prefix%/}/bin"
	asset="aws-use_${os}_${arch}.tar.gz"

	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT
	trap 'exit 130' INT TERM HUP

	echo "Downloading $asset ($tag)…"
	curl -fsSL --retry 3 -o "$tmp/$asset" "$base/$asset" ||
		die "download failed: $base/$asset (does release '$tag' exist?)"
	curl -fsSL --retry 3 -o "$tmp/checksums.txt" "$base/checksums.txt" ||
		die "download failed: $base/checksums.txt"

	want=$(awk -v f="$asset" '$2 == f {print $1}' "$tmp/checksums.txt")
	[ -n "$want" ] || die "$asset is not listed in checksums.txt"
	got=$(sha256 "$tmp/$asset")
	[ "$got" = "$want" ] || die "checksum mismatch for $asset (expected $want, got $got)"
	verify_provenance "$tmp/$asset"

	tar -xzf "$tmp/$asset" -C "$tmp" aws-use
	mkdir -p "$bindir"
	# Replacing a copy is an upgrade: the hook and PATH are already set up.
	previous=
	if [ -x "$bindir/aws-use" ]; then
		previous=$("$bindir/aws-use" version 2>/dev/null) || previous=unknown
	fi
	install -m 0755 "$tmp/aws-use" "$bindir/aws-use"
	installed=$("$bindir/aws-use" version) ||
		die "installed $bindir/aws-use, but it does not run on this machine"
	if [ -n "$previous" ]; then
		echo "Replaced aws-use $previous with $installed at $bindir/aws-use"
		return
	fi
	echo "Installed aws-use $installed to $bindir/aws-use"

	# $SHELL is the login shell, not this sh, so it names the file the user
	# edits. Under sudo, HOME and SHELL are root's, so name neither.
	shell=${SHELL:-}
	if [ -n "${SUDO_USER:-}" ]; then shell=; fi
	case "${shell##*/}" in
	zsh) rc="$HOME/.zshrc" ;;
	bash) rc="$HOME/.bashrc" ;;
	*) rc="your ~/.zshrc or ~/.bashrc (the hook supports zsh and bash)" ;;
	esac

	echo
	echo "Finish by adding to $rc, then restarting your shell:"
	echo
	case ":$PATH:" in
	*":$bindir:"*) ;;
	*) echo "  export PATH=\"$bindir:\$PATH\"" ;;
	esac
	# shellcheck disable=SC2016 # printed literally for the user's rc file
	echo '  eval "$(aws-use shellenv)"'
}

main
