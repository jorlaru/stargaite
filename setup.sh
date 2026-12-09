#!/usr/bin/env bash
# setup.sh: the bootstrap of the console (docs/design/phase-7.md section 3).
# It answers help and a usage error itself, then checks bash, the root rule
# and Docker with Compose and its buildx component, exports
# bin/stargaite-console when it is missing or of another version than this
# clone, and runs it with the arguments: every subcommand is the console's.
# At a release tag it downloads the release's console instead, checked
# against the release's SHA256SUMS, and needs curl rather than buildx.
#
# The whole body is in functions and the last line runs main, then exit: bash
# reads a script as it runs, so a change to this file while it runs cannot
# change the lines still to run.
set -u

say() { printf '%s\n' "$*"; }

die() {
	printf 'setup.sh: %s\n' "$*" >&2
	exit 1
}

usage_error() {
	printf 'setup.sh: %s\n' "$*" >&2
	exit 2
}

# at_least VERSION MINIMUM: true when the dotted VERSION, with or without a
# leading v, is MINIMUM or later.
at_least() {
	local -a a b
	local i x
	IFS=. read -ra a <<<"${1#v}"
	IFS=. read -ra b <<<"$2"
	for i in 0 1 2; do
		x=${a[i]-0}
		x=${x%%[!0-9]*}
		((${x:-0} != b[i])) && return $((${x:-0} < b[i]))
	done
	return 0
}

# root_rule: root in a clone that belongs to another user is refused before
# anything is written, git objects included.
root_rule() {
	if [[ $(id -u) == 0 && $(stat -c %u .) != 0 ]]; then
		die "run as root in a clone that belongs to another user, setup.sh would leave root-owned files (.env, tls/, backups/, git objects) that break its next run and that user's git: run it as the clone's owner"
	fi
}

# check_docker: Docker, its daemon, Compose and a .env Compose reads, or what
# is missing appended to the caller's missing.
check_docker() {
	local v
	if ! command -v docker >/dev/null; then
		missing+=("Docker: see https://docs.docker.com/engine/install/")
	elif ! v=$(docker info --format '{{.ServerVersion}}' 2>&1); then
		if [[ $v == *"permission denied"* ]]; then
			missing+=("permission to use Docker: run as root, or join the docker group, which is equivalent to root: sudo usermod -aG docker \"\$USER\", then log in again")
		else
			missing+=("a reachable Docker daemon (docker info: ${v%%$'\n'*}): sudo systemctl start docker")
		fi
	elif ! v=$(docker compose version --short 2>/dev/null) || ! at_least "$v" 2.24.4; then
		missing+=("Docker Compose 2.24.4 or later${v:+, found $v}: see https://docs.docker.com/compose/install/linux/")
	elif ! v=$(docker compose ps -q 2>&1 >/dev/null); then
		# Compose quotes the rest of a .env line it cannot parse, which may be
		# a credential: its words after the line number are left out.
		v=${v%%$'\n'*}
		[[ $v =~ ^(.*line\ [0-9]+) ]] && v=${BASH_REMATCH[1]}
		missing+=("a .env and compose.override.yaml that Compose reads (docker compose ps: ${v%%$'\n'*})")
	fi
}

# report_missing: nothing missing, or all of it with where to get it (nothing
# is ever installed here), then exit 1.
report_missing() {
	((${#missing[@]} == 0)) && return 0
	say "setup.sh needs, before anything else:"
	printf '  - %s\n' "${missing[@]}"
	exit 1
}

# clone_version: STARGAITE_VERSION, the clone's git describe as make image
# takes it, dev without git; exported for the build.
clone_version() {
	command -v git >/dev/null && STARGAITE_VERSION=$(git describe --tags --always --dirty 2>/dev/null) || STARGAITE_VERSION=dev
	export STARGAITE_VERSION
}

# release_of ARGS...: at a release, release is set to the URL of its assets,
# arch to the Docker daemon's, and STARGAITE_VERSION to its tag; otherwise
# release stays empty (docs/design/phase-8.md section 7). A release is a
# clean, detached HEAD that a tag vX.Y.Z or vX.Y.Z-rc.N points at, with no
# --rebuild among ARGS, whose origin is a github.com repository, on a daemon
# of amd64 or arm64, the image's platforms. Of two such tags on one commit
# the newest wins, a final release over its candidates. Nothing is decided
# while a prerequisite is missing, which report_missing then names. origin's
# URL is never printed: it may hold a token.
release_of() {
	local a t tag="" darch
	release=""
	((${#missing[@]} == 0)) || return 0
	case $STARGAITE_VERSION in dev | *-dirty) return 0 ;; esac
	for a; do [[ $a == --rebuild ]] && return 0; done
	git symbolic-ref -q HEAD >/dev/null && return 0
	while read -r t; do
		[[ $t =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-rc\.[0-9]+)?$ ]] && tag=$t && break
	done < <(git -c versionsort.suffix=-rc tag --points-at HEAD --sort=-v:refname 'v*' 2>/dev/null)
	[[ -n $tag ]] || return 0
	# The daemon's architecture, not the kernel's: a 32-bit userland on a
	# 64-bit kernel pulls the image of its own.
	darch=$(docker version --format '{{.Server.Arch}}' 2>/dev/null)
	case $darch in
	amd64 | arm64) arch=$darch ;;
	*)
		say "release $tag has no image for this Docker, ${darch:-of an unknown architecture}, so it is built from source here" >&2
		return 0
		;;
	esac
	if [[ ! $(git remote get-url origin 2>/dev/null) =~ ^(https://github\.com/|git@github\.com:|ssh://git@github\.com/)([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)$ ]]; then
		say "origin is not a github.com repository, so release $tag is built from source here" >&2
		return 0
	fi
	release=https://github.com/${BASH_REMATCH[2]%.git}/releases/download/$tag
	STARGAITE_VERSION=$tag
}

# get FILE: the release's FILE into bin/.release, over HTTPS only, within
# 300 s and never retried. A failure exits 1 and builds nothing: a release
# that cannot be had is said, never replaced by a build.
get() {
	curl --proto '=https' --proto-redir '=https' --tlsv1.2 -fsSL --connect-timeout 10 --max-time 300 -o "bin/.release/$1" "$release/$1" && return 0
	rm -rf bin/.release
	die "$1 of release $STARGAITE_VERSION was not downloaded (curl's error is above); nothing was built or installed. A branch builds from source: git switch -c <name>, then ./setup.sh"
}

# fetch_release: the console of this release for arch and image.txt, its
# image by digest, downloaded and each checked against the release's
# SHA256SUMS, then moved to bin/stargaite-console and bin/stargaite-image.
# A checksum that does not match, an image.txt that is no <ref>@sha256:<hex>
# or a console of another version exits 1 and installs nothing.
fetch_release() {
	local console=stargaite-console-linux-$arch sum name l
	local -a lines=()
	{ rm -rf bin/.release && mkdir -p bin/.release; } || die "bin/.release was not made"
	get SHA256SUMS
	while read -r sum name; do
		[[ $name == "$console" || $name == image.txt ]] && lines+=("$sum  $name")
	done <bin/.release/SHA256SUMS
	if ((${#lines[@]} != 2)) || [[ ${lines[0]#*  } == "${lines[1]#*  }" ]]; then
		rm -rf bin/.release
		die "SHA256SUMS of release $STARGAITE_VERSION does not list $console and image.txt once each; nothing was built or installed"
	fi
	get "$console"
	get image.txt
	for l in "${lines[@]}"; do
		if ! (cd bin/.release && sha256sum -c --quiet --strict - <<<"$l" >/dev/null 2>&1); then
			rm -rf bin/.release
			die "the checksum of ${l#*  } does not match SHA256SUMS of release $STARGAITE_VERSION; nothing was built or installed"
		fi
	done
	if [[ ! $(<bin/.release/image.txt) =~ ^[a-z0-9][a-z0-9._/-]*@sha256:[0-9a-f]{64}$ ]]; then
		rm -rf bin/.release
		die "image.txt of release $STARGAITE_VERSION is not <image>@sha256:<digest>; nothing was installed"
	fi
	chmod +x "bin/.release/$console"
	if [[ $(timeout 10 "bin/.release/$console" --version 2>/dev/null) != "$STARGAITE_VERSION" ]]; then
		rm -rf bin/.release
		die "the console of release $STARGAITE_VERSION reports another version; nothing was installed"
	fi
	if ! { mv bin/.release/image.txt bin/stargaite-image && mv "bin/.release/$console" bin/stargaite-console; }; then
		rm -rf bin/.release bin/stargaite-image
		die "the release's console was not moved into bin/"
	fi
	rm -rf bin/.release
}

# console ARGS...: this script becomes the console, bin/stargaite-console
# (docs/design/phase-7.md section 3), run with ARGS. It is exported first from
# the Dockerfile's console stage when it is missing, reports another version
# than the clone's, or either is dev or dirty. The export needs Docker's
# buildx component; it is bounded to 20 minutes, and killed 10 s later if it
# outlives the stop; --foreground keeps it in the terminal's process group,
# so that Ctrl-C reaches it. At a release (release_of), the release's console
# is downloaded instead, when it is missing or of another version, and
# STARGAITE_RELEASE_IMAGE names its image to the console; it is unset
# everywhere else.
console() {
	local -a missing=()
	local have="" release="" arch=""
	root_rule
	check_docker
	clone_version
	release_of "$@"
	if [[ -n $release ]]; then
		command -v curl >/dev/null || missing+=("curl, which downloads the console of release $STARGAITE_VERSION: from your system's packages")
	else
		((${#missing[@]})) || docker buildx version >/dev/null 2>&1 ||
			missing+=("Docker's buildx component, which builds the console: docker-buildx-plugin from Docker's packages, or docker-buildx on Debian")
	fi
	report_missing
	[[ -x bin/stargaite-console ]] && have=$(timeout 10 bin/stargaite-console --version 2>/dev/null)
	if [[ -n $release ]]; then
		[[ $have == "$STARGAITE_VERSION" && -f bin/stargaite-image ]] || fetch_release
		STARGAITE_RELEASE_IMAGE=$(<bin/stargaite-image)
		export STARGAITE_RELEASE_IMAGE
	else
		unset STARGAITE_RELEASE_IMAGE
		rm -f bin/stargaite-image # a release's image, which only its console, beside it, may name
		if [[ $have != "$STARGAITE_VERSION" || $have == dev || $have == *-dirty ]]; then
			say "building the console, version $STARGAITE_VERSION, into bin/" >&2 # never in the output of cli
			# --quiet: only a failure prints, on standard error.
			VERSION=$STARGAITE_VERSION DOCKER_BUILDKIT=1 timeout --foreground -k 10 1200 \
				docker build --quiet --build-arg VERSION --target console --output type=local,dest=bin . >/dev/null ||
				die "the console was not built within 20 minutes or failed; Docker's output is above"
		fi
	fi
	exec bin/stargaite-console "$@"
}

usage() {
	printf '%s\n' "usage: ./setup.sh [subcommand] [flags]

The bootstrap of the console: with no subcommand, the status, or at a
terminal before anything is set up, the first run; a subcommand runs its
task, guided at a terminal and by its flags without one, where a missing
answer exits 2 naming its flag.

subcommands:
  install   the first run: this machine, then a provider, an alias with its
            fallbacks and a key, each kept when it exists, then a first
            answer; the default at a terminal before anything is set up
  provider  add providers and their keys; each key is checked for free before it is written
  alias     an alias toward a provider's model, with fallbacks from any provider (--fallback a/m,b/m);
            on an alias that exists it adds fallbacks, at a terminal picked from a list;
            its new targets are checked first, each paid call counted and announced
  key       a client key for one or more aliases (--alias a,b; main), shown once, then a first answer
  status    what exists, what needs attention with the command that fixes it, and what
            to do next; nothing paid; with --check, first whether the clone's upstream
            has an upgrade
  cli       the proxy's admin CLI in the container, its arguments unchanged:
            ./setup.sh cli --help lists its commands
  secret    <VAR>... writes variables in .env, each typed hidden at a terminal, or one
            line each of standard input without one, then recreates the container once;
            --unset removes them
  remote    publish the data plane beyond loopback, always with TLS: your
            certificate or a self-signed one; run again, it renews it
  logs      the container's last log lines; at a terminal it then follows them until Esc
  stop, start, restart
            the container; stop and restart need --yes without a terminal
  backup    a copy of the store into backups/
  restore   put a copy back (--from <file>, --yes): keys revoked since come back,
            spend since is forgotten; the container is stopped and started again
  uninstall the container, its images and the console; the volume, .env, the
            override, backups/ and tls/ are kept (--yes)
  upgrade   fast-forward this clone to its upstream and rebuild, keeping the
            previous image and taking a backup just before the new version
            starts, then checking it; it prints the way back. At a release
            tag it pulls the release's image instead: git checkout <newer
            tag>, then ./setup.sh upgrade
  help      this text

install flags, which provider, alias and key take for their steps:
  --port <n>                the host port of the data plane on 127.0.0.1 (4000)
  --provider <name>         a preset, a provider already added, or a new name
  --base-url <url>          the provider's base URL, when its preset has none
  --protocol <p>            a new provider's protocol: openai or anthropic (openai)
  --api-key-env <VAR>       a new provider's credential variable, or none
  --key-env <VAR>           the variable of this script's environment that
                            holds the credential; typed hidden otherwise
  --replace                 replace the credential already in .env
  --allow-private-network   allow a plain-HTTP or private provider URL
  provider also takes several: --provider a,b with --key-env a=VAR,b=VAR;
  then --base-url, --protocol, --api-key-env and --allow-private-network
  are refused
  --model <id>              the model id at the provider
  --reverify                verify the target again although it is verified
  --alias <name>            the alias clients call (main)
  --max-output-tokens <n>   the alias's output cap, for an anthropic target (8192)
  --effort <level>          the alias's default reasoning effort (none)
  --fallback <p/m,…>        the alias's fallbacks, in order, of providers added
  --input-price <usd>, --output-price <usd>
                            per million tokens, when a budget reaches the new
                            target unpriced
  --key-name <name>         the client key's name (my-app)
  --rpm-limit <n>           the client key's requests a minute (60)
  --yes                     confirm a change that replaces something or
                            briefly interrupts traffic, without a terminal

remote flags, with --yes:
  --address <a,b>           IPv4 addresses of this host to publish on beside
                            127.0.0.1 (those published; none the first time)
  --tls <choice>            own, your certificate, or self-signed, made here
  --tls-cert <file>, --tls-key <file>
                            your certificate chain and its key, in PEM, as
                            absolute paths
  --tls-name <name>         the name on it that the admin CLI reaches it by
  --tls-ca <file>           the private CA that signed it, as an absolute
                            path (none: a public CA)

upgrade flags, with --yes:
  --rebuild                 rebuild this clone's version, without fetching
  --legacy-backup <file>    a copy made by hand, when the running version
                            predates backup -; the console says how to make it

At a release tag (git clone --branch vX.Y.Z), install and upgrade download
the release's console and pull its signed image, each checked against the
release's SHA256SUMS, instead of building them; a branch and upgrade
--rebuild build from source. docs/release.md says how to verify a release.

Everything else (change or remove a provider, an alias or a key, budgets,
traces, usage and cost) is the admin CLI: ./setup.sh cli --help, and
docs/reference.md, \"From the console to the CLI\"."
}

main() {
	if ((BASH_VERSINFO[0] < 4 || (BASH_VERSINFO[0] == 4 && BASH_VERSINFO[1] < 4))); then
		printf 'setup.sh: needs bash 4.4 or later; this is %s\n' "$BASH_VERSION" >&2
		exit 1
	fi
	trap 'exit 130' INT
	trap 'exit 143' TERM
	# help and a usage error need no Docker and no build (design section 3).
	case ${1-} in
	help | --help | -h)
		usage
		exit 0
		;;
	"") [[ -t 0 && -t 1 ]] || usage_error "no subcommand; ./setup.sh help lists them" ;;
	install | provider | alias | key | status | cli | secret | remote | logs | stop | start | restart | backup | restore | uninstall | upgrade) ;;
	*) usage_error "unknown subcommand \"$1\"; ./setup.sh help lists them" ;;
	esac
	if [[ ${BASH_SOURCE[0]} == */* ]]; then
		cd -- "${BASH_SOURCE[0]%/*}" || exit 1
	fi
	[[ -f compose.yaml ]] || die "compose.yaml is not beside setup.sh: run it from the clone of stargaite"
	console "$@"
}

main "$@"; exit
