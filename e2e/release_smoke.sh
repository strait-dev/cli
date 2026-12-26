#!/usr/bin/env bash
# release_smoke.sh checks a published release of the strait CLI: it downloads the archives and
# checksums of VERSION from GitHub Releases, verifies every checksum, and runs each binary this
# machine can run (natively, under qemu-user for another Linux arch, under Rosetta for darwin/amd64 on
# Apple Silicon, under wine for Windows). Each binary must:
#   - report VERSION and its own os/arch from `strait version`;
#   - describe itself with `strait commands --json` and print `strait guide`;
#   - refuse `strait whoami` with no key: exit 4 and the JSON error code authentication_required;
#   - start within the time limit (1s native, 15s emulated).
# On macOS with Homebrew it also checks that `brew install strait-dev/tap/strait`, the documented
# command, would install VERSION: the tap is updated, and the name must resolve to the cask of VERSION
# and to no formula. Nothing is installed. Set STRAIT_SMOKE_BREW=0 to skip it.
#
# Usage: e2e/release_smoke.sh VERSION [os/arch ...]   (VERSION without the v, e.g. 0.2.1)
# With no targets it tries all six and skips the ones it cannot run here. It exits 1 if any target
# fails, and 2 when the download or a checksum fails.
set -euo pipefail

version=${1:?usage: release_smoke.sh VERSION [os/arch ...]}
shift
targets=("$@")
[ ${#targets[@]} -gt 0 ] || targets=(linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64)
repo=${STRAIT_SMOKE_REPO:-strait-dev/cli}
base="https://github.com/$repo/releases/download/v$version"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

sha256() {
	if command -v sha256sum >/dev/null; then sha256sum "$1" | cut -d' ' -f1; else shasum -a 256 "$1" | cut -d' ' -f1; fi
}

curl -fsSL "$base/checksums.txt" -o "$work/checksums.txt" || { echo "cannot download $base/checksums.txt"; exit 2; }

host_os=$(uname -s | tr '[:upper:]' '[:lower:]')
case "$(uname -m)" in x86_64 | amd64) host_arch=amd64 ;; arm64 | aarch64) host_arch=arm64 ;; *) host_arch=$(uname -m) ;; esac

# runner prints the command prefix that runs a binary of os/arch here, or nothing when it cannot.
runner() {
	local os=$1 arch=$2
	if [ "$os" = "$host_os" ] && [ "$arch" = "$host_arch" ]; then echo native; return; fi
	case "$host_os/$os/$arch" in
	linux/linux/arm64) command -v qemu-aarch64 >/dev/null && echo qemu-aarch64 ;;
	linux/linux/amd64) command -v qemu-x86_64 >/dev/null && echo qemu-x86_64 ;;
	darwin/darwin/amd64) arch -x86_64 /usr/bin/true 2>/dev/null && echo "arch -x86_64" ;;
	linux/windows/amd64) command -v wine >/dev/null && echo wine ;;
	esac
	return 0
}

# elapsed runs a command and prints how long it took, in milliseconds.
elapsed() {
	local start end
	start=$(python3 -c 'import time; print(int(time.time()*1000))')
	"$@" >/dev/null 2>&1 || true
	end=$(python3 -c 'import time; print(int(time.time()*1000))')
	echo $((end - start))
}

failed=0
for target in "${targets[@]}"; do
	os=${target%/*}
	arch=${target#*/}
	ext=tar.gz
	bin=strait
	[ "$os" = windows ] && { ext=zip; bin=strait.exe; }
	archive="strait_${version}_${os}_${arch}.$ext"
	dir="$work/$os-$arch"
	mkdir -p "$dir"

	curl -fsSL "$base/$archive" -o "$dir/$archive" || { echo "FAIL $target: cannot download $archive"; exit 2; }
	want=$(awk -v f="$archive" '$2 == f { print $1 }' "$work/checksums.txt")
	got=$(sha256 "$dir/$archive")
	if [ -z "$want" ] || [ "$want" != "$got" ]; then
		echo "FAIL $target: checksum of $archive does not match checksums.txt"
		exit 2
	fi

	how=$(runner "$os" "$arch")
	if [ -z "$how" ]; then
		echo "SKIP $target: checksum ok, no way to run it on $host_os/$host_arch"
		continue
	fi
	if [ "$ext" = zip ]; then (cd "$dir" && unzip -q "$archive"); else tar -xzf "$dir/$archive" -C "$dir"; fi

	run=()
	[ "$how" = native ] || read -r -a run <<<"$how"
	run+=("$dir/$bin")
	home="$dir/home"
	mkdir -p "$home"
	# A clean home with no key, no config and no keychain entry; Windows reads APPDATA.
	env_clean=(env -u STRAIT_API_KEY -u STRAIT_SERVER -u STRAIT_PROJECT -u STRAIT_CONTEXT
		HOME="$home" XDG_CONFIG_HOME="$home/.config" XDG_STATE_HOME="$home/.state" WINEDEBUG=-all)

	problems=()
	ver=$("${env_clean[@]}" "${run[@]}" version --format json 2>/dev/null || true)
	grep -q "\"version\": \"$version\"" <<<"$ver" || problems+=("version is not $version")
	grep -q "\"os_arch\": \"$os/$arch\"" <<<"$ver" || problems+=("os_arch is not $os/$arch")

	"${env_clean[@]}" "${run[@]}" commands --json 2>/dev/null | python3 -c 'import json,sys; d=json.load(sys.stdin); assert d["name"]=="strait"' 2>/dev/null ||
		problems+=("commands --json is not the command tree")
	guide=$("${env_clean[@]}" "${run[@]}" guide 2>/dev/null || true)
	[ "${guide%%$'\n'*}" = "# Strait guide for coding agents" ] || problems+=("guide does not print the guide")

	code=0
	out=$("${env_clean[@]}" "${run[@]}" whoami 2>/dev/null </dev/null) || code=$?
	[ "$code" = 4 ] || problems+=("whoami without a key exited $code, want 4")
	grep -q '"code": "authentication_required"' <<<"$out" || problems+=("whoami without a key did not print authentication_required")

	limit=1000
	[ "$how" = native ] || limit=15000
	ms=$(elapsed "${env_clean[@]}" "${run[@]}" version)
	[ "$ms" -le "$limit" ] || problems+=("version took ${ms}ms, limit ${limit}ms")

	if [ ${#problems[@]} -eq 0 ]; then
		echo "PASS $target ($how, version in ${ms}ms)"
	else
		failed=1
		for p in "${problems[@]}"; do echo "FAIL $target ($how): $p"; done
	fi
done

# brew_check fails when the documented Homebrew command would not install VERSION.
brew_check() {
	if [ "$host_os" != darwin ] || [ "${STRAIT_SMOKE_BREW:-1}" = 0 ] || ! command -v brew >/dev/null; then
		echo "SKIP brew: needs macOS with Homebrew"
		return 0
	fi
	brew tap strait-dev/tap >/dev/null 2>&1 || true
	brew update --quiet >/dev/null 2>&1 || true
	local got
	got=$(brew info --json=v2 strait-dev/tap/strait 2>/dev/null | python3 -c '
import json, sys
d = json.load(sys.stdin)
print(" ".join(["formula:" + f["versions"]["stable"] for f in d["formulae"]] + ["cask:" + c["version"] for c in d["casks"]]))
' 2>/dev/null || true)
	if [ "$got" = "cask:$version" ]; then
		echo "PASS brew: brew install strait-dev/tap/strait installs the cask $version"
	else
		echo "FAIL brew: brew install strait-dev/tap/strait resolves to '${got:-nothing}', want cask:$version"
		failed=1
	fi
}
brew_check
exit $failed
