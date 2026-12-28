#!/usr/bin/env bash
# Tests deploy.sh against a temporary folder in place of the server: bash infra/research/deploy_test.sh [part of a case name]
# The fake ssh runs the remote commands for real in that folder, so the cases check results.
# RESEARCH_TEST_ROOT is the folder. deploy.sh may accept it only when RESEARCH_HOST is test@research.invalid,
# a name that can never resolve. Time passes only through the fake sleep and date, on both sides.
# With bwrap installed, deploy.sh can write only to the temporary folder and has no network.
set -uo pipefail
umask 022

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
for tool in git jq rsync duckdb flock; do
	type -P "$tool" >/dev/null || { echo "this test needs $tool" >&2; exit 2; }
done
real_date=$(type -P date) real_sleep=$(type -P sleep) real_install=$(type -P install) real_rsync=$(type -P rsync)
real_duckdb=$(readlink -f "$(type -P duckdb)")

work=$(mktemp -d)
trap 'rm -r "$work"' EXIT
"$real_duckdb" "$work/old.duckdb" "create table t as select 'old' as v" >/dev/null
"$real_duckdb" "$work/new.duckdb" "create table t as select 'new' as v, md5(random()::varchar) as h from range(60000)" >/dev/null

secret_names=(MARKET_DATABASE_URL KHARO_ADMIN_SESSION RESEARCH_TOKEN RESEARCH_S3_ACCESS_KEY RESEARCH_S3_SECRET_KEY DEEPSEEK_API_KEY)
# Each value holds one of these, so a leak is found whatever quoting surrounds it.
markers=(Zq1CoreDatabaseUrl7 Zq2CoreAdminSessio7 Zq3CoreResearchTok7 Zq4CoreStorageAcce7 Zq5CoreStorageSecr7 Zq6CoreDeepseekKey7 Zq7CorePreviousTok7 Zq8CorePrivateName7)

# --- The fakes ---

write_fakes() {
	mkdir -p "$box/bin" "$box/rbin"
	cat >"$box/lib" <<EOF
box=$box server=$box/server state=$box/state
real_date=$real_date real_sleep=$real_sleep real_install=$real_install real_rsync=$real_rsync
EOF
	cat >>"$box/lib" <<'EOF'
me=${0##*/}
side=local
[[ ${0%/*} == */rbin ]] && side=server
log() { printf '%s\n' "$side $me $*" >>"$state/calls"; }
advance() { ( flock 9; echo $(($(<"$state/clock") + $1)) >"$state/clock" ) 9>"$state/clock.lock"; }
key() { find "$1" -maxdepth 0 -printf '%i-%B@\n'; }
# Owners by inode and birth time, so they follow a rename.
own() { printf '%s %s %s\n' "$(key "$1")" "$2" "$3" >>"$state/owners"; }
files() { find "$server" -printf '%i-%B@\n' 2>/dev/null | sort; }
# Files that appeared since belong to the user who ran the command, unless chown or install said otherwise.
claim() { # user, files before
	comm -13 <(echo "$2") <(files) | awk -v user="$1" '
		FILENAME != "-" { seen[$1 $2] = 1; next }
		!(($1 "u") in seen) { print $1, "u", user }
		!(($1 "g") in seen) { print $1, "g", user }' "$state/owners" - >"$state/new.$$"
	cat "$state/new.$$" >>"$state/owners"
}
# Cuts the power of the server at the point named in the file cut: everything sudo started dies at once, without cleanup.
cut_power() {
	[[ -e $state/cut && -n ${top:-} ]] || return 0
	local env=$server/etc/kharo/worker.env unit=$server/etc/systemd/system/researchd.service pid=$PPID all=("$$")
	cmp -s "$env" "$state/good/worker.env" || : >"$state/cut-seen"
	case $(<"$state/cut") in
	settings) ! cmp -s "$env" "$state/good/worker.env" || return 0 ;;
	service) ! cmp -s "$unit" "$state/good/researchd.service" || return 0 ;;
	current) [[ $(readlink "$server/opt/kharo/current") != "$(<"$state/good/current")" ]] || return 0 ;;
	started) [[ $me == curl ]] || return 0 ;;
	restoring) [[ -e $state/cut-seen ]] && cmp -s "$env" "$state/good/worker.env" || return 0 ;;
	esac
	while [[ $pid != "$top" && $pid -gt 1 ]]; do
		all+=("$pid")
		pid=$(awk '/^PPid:/ { print $2 }' "/proc/$pid/status")
	done
	: >"$state/cut-done"
	kill -9 "$top" "${all[@]}"
}
need_root() { [[ ${as:-} == root ]] || { echo "$me: Operation not permitted" >&2; exit 1; }; }
known() { [[ $1 =~ ^(root|research|deploy|postgres)$ ]] || { echo "$me: invalid user: '$1'" >&2; exit 1; }; }
EOF

	fake bin sleep <<'EOF'
advance "$(awk -v s="${1%s}" 'BEGIN { printf "%d", s * 1000 }')"
exec "$real_sleep" 0.01
EOF
	fake bin date <<'EOF'
for arg; do
	case $arg in -d* | --date* | -r* | -f* | -s*) exec "$real_date" "$@" ;; esac
done
exec "$real_date" -d "@$((1798300800 + $(<"$state/clock") / 1000))" "$@"
EOF
	fake bin curl <<'EOF'
log "$@"
cut_power
fail= out= format= max= retry=0 refused= url=
while (($#)); do
	case $1 in
	--fail | --fail-with-body) fail=1 ;;
	--output) out=$2; shift ;;
	--write-out) format=$2; shift ;;
	--max-time) max=$2; shift ;;
	--retry) retry=$2; shift ;;
	--retry-connrefused | --retry-all-errors) refused=1 ;;
	--connect-timeout | --retry-delay | --retry-max-time | --noproxy) shift ;;
	--*) ;;
	-*)
		letters=${1#-}
		while [[ -n $letters ]]; do
			letter=${letters:0:1} letters=${letters:1}
			[[ $letter == f ]] && fail=1
			if [[ $letter == [owmHX] ]]; then
				value=$letters letters=
				if [[ -z $value ]]; then value=$2; shift; fi
				case $letter in o) out=$value ;; w) format=$value ;; m) max=$value ;; esac
			fi
		done
		;;
	*) url=$1 ;;
	esac
	shift
done
attempt() {
	code=000 rc=7
	[[ $side == server && $url =~ ^(http://)?(127\.0\.0\.1|localhost):8790/ready$ && -s $state/running ]] || return
	local spec=2 version
	version=$(<"$state/running")
	[[ -e $state/ready/$version ]] && spec=$(<"$state/ready/$version")
	case $spec in
	never) code=503 rc=0 ;;
	slow)
		# The real handler gives up after five seconds.
		if [[ -n $max ]] && ((${max%%.*} < 5)); then
			advance $((${max%%.*} * 1000)); rc=28
		else
			advance 5000; code=503 rc=0
		fi
		;;
	*) (($(<"$state/clock") - $(<"$state/started") >= spec * 1000)) && code=204 rc=0 ;;
	esac
}
while :; do
	attempt
	((retry-- > 0)) || break
	[[ $code == 503 || $rc == 28 || ($rc == 7 && -n $refused) ]] || break
	"$box/bin/sleep" 1
done
[[ $rc == 0 && $code == 503 && -n $fail ]] && rc=22
[[ -n $out && $rc == 0 ]] && : >"$out"
[[ -n $format ]] && printf '%b' "${format//%\{http_code\}/$code}"
[[ $rc == 0 ]] || echo "curl: ($rc) failed" >&2
exit $rc
EOF
	for name in sleep date curl; do cp "$box/bin/$name" "$box/rbin/$name"; done

	fake bin ssh <<'EOF'
log "$@"
user= none=
while (($#)); do
	case $1 in
	-O) exit 0 ;;
	-l) user=$2@; shift 2 ;;
	-[BbcDEeFIiJLmopQRSWw]) shift 2 ;;
	-[BbcDEeFIiJLlmOopQRSWw]*) shift ;;
	-*) [[ $1 == *N* ]] && none=1; shift ;;
	*) break ;;
	esac
done
target=$user${1:-}
shift
if [[ $target != test@research.invalid || -e $state/unreachable ]]; then
	echo "ssh: connect to host $target port 22: No route to host" >&2
	exit 255
fi
[[ -n $none ]] && exit 0
command="$*"
remote() {
	( exec -c "$BASH" --noprofile --norc "$box/login" "$command" )
	local rc=$?
	claim deploy ""
	return $rc
}
if [[ ! -e $state/drop ]]; then
	remote
	rc=$?
	[[ ! -e $state/cut-done ]] || rc=255
	exit $rc
fi
# The connection drops after this many bytes: the remote command then reads an end of file, as with sshd.
bytes=$(<"$state/drop") mark=$state/dropped.$$
remote < <(
	# Byte by byte, because dd counts a short read as a whole block.
	LC_ALL=C dd bs=1 count="$bytes" 2>"$mark.log"
	grep -q "^$bytes bytes" "$mark.log" && : >"$mark"
)
rc=$?
if [[ -e $mark ]]; then
	echo "Connection to research.invalid closed by remote host." >&2
	exit 255
fi
exit $rc
EOF
	cat >"$box/login" <<EOF
export HOME=$box/server/home/deploy USER=deploy LOGNAME=deploy TMPDIR=$box/server/tmp LANG=C.UTF-8
export PATH=$box/rbin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
EOF
	cat >>"$box/login" <<'EOF'
cd "$HOME"
umask 022
if [[ -n $1 ]]; then exec bash -c "$1"; fi
exec bash
EOF

	fake bin rsync <<'EOF'
log "$@"
if [[ -e $state/hold ]] && mkdir "$state/held" 2>/dev/null; then
	for ((i = 0; i < 1200; i++)); do
		[[ -e $state/hold ]] || break
		"$real_sleep" 0.05
	done
fi
exec "$real_rsync" "$@"
EOF
	for name in scp sftp npm npx; do
		fake bin "$name" <<'EOF'
log "$@"
echo "$me is not part of this test" >&2
exit 1
EOF
	done

	fake bin go <<'EOF'
log "$@"
[[ ${1:-} == -C ]] && { cd "$2"; shift 2; }
[[ ${1:-} == build ]] || exit 0
shift
[[ -e $state/go-fails ]] && { echo "build failed" >&2; exit 1; }
[[ -f go.mod ]] || { echo "go: go.mod file not found" >&2; exit 1; }
out= trim=no packages=()
while (($#)); do
	case $1 in
	-C) cd "$2"; shift ;;
	-o) out=$2; shift ;;
	-o=*) out=${1#-o=} ;;
	-trimpath) trim=yes ;;
	-ldflags | -tags | -p | -gcflags | -mod) shift ;;
	-*) ;;
	*) packages+=("$1") ;;
	esac
	shift
done
for package in "${packages[@]}"; do
	path=cmd/${package##*/}
	[[ -d $path ]] || { echo "package $package is not in std" >&2; exit 1; }
	file=${out:-.}
	[[ $file == */ || -d $file ]] && file=${file%/}/${package##*/}
	{
		echo "$path $(<VERSION) CGO=${CGO_ENABLED:-} ${GOOS:-}/${GOARCH:-} trimpath=$trim"
		head -c 150000 /dev/urandom | base64 -w0
	} >"$state/built.$$"
	"$real_install" -D -m "$(printf %o $((0777 & ~$(umask))))" "$state/built.$$" "$file"
done
EOF
	fake bin pnpm <<'EOF'
log "$@"
[[ -e $state/pnpm-fails ]] && { echo "install failed" >&2; exit 1; }
flags=" $* "
while (($#)); do
	case $1 in
	-C | --dir) cd "$2"; shift ;;
	--dir=*) cd "${1#--dir=}" ;;
	esac
	shift
done
for flag in install --frozen-lockfile --ignore-scripts --prod --config.node-linker=hoisted; do
	[[ $flags == *" $flag "* ]] || { echo "pnpm ran without $flag" >&2; exit 1; }
done
[[ -f package.json && -f pnpm-lock.yaml ]] || { echo "no lock file in $PWD" >&2; exit 1; }
mkdir -p node_modules/.bin node_modules/@deepseek-ai/dsh/bin
echo '{"name":"@deepseek-ai/dsh"}' >node_modules/@deepseek-ai/dsh/package.json
printf '#!/bin/sh\necho dsh\n' >"$state/dsh.$$"
"$real_install" -m "$(printf %o $((0777 & ~$(umask))))" "$state/dsh.$$" node_modules/@deepseek-ai/dsh/bin/dsh.js
ln -sfn ../@deepseek-ai/dsh/bin/dsh.js node_modules/.bin/dsh
EOF

	# The server has none of these.
	for name in jq go pnpm npm npx sops yq; do
		fake rbin "$name" <<'EOF'
log "$@"
echo "bash: $me: command not found" >&2
exit 127
EOF
	done
	ln -s "$real_duckdb" "$box/rbin/duckdb"
	if type -P node >/dev/null; then ln -s "$(readlink -f "$(type -P node)")" "$box/rbin/node"; fi

	fake rbin sudo <<'EOF'
log "$@"
user=root
while (($#)); do
	case $1 in
	-u) user=$2; shift 2 ;;
	-g | -p | -C) shift 2 ;;
	--) shift; break ;;
	-*) shift ;;
	*) break ;;
	esac
done
(($#)) || exit 0
known "$user"
before=$(files)
( exec -c "$BASH" --noprofile --norc "$box/sudo-login" "$user" "$@" )
rc=$?
claim "$user" "$before"
exit $rc
EOF
	cp "$box/rbin/sudo" "$box/rbin/runuser"
	cat >"$box/sudo-login" <<EOF
export HOME=/root TMPDIR=$box/server/tmp LANG=C.UTF-8 PATH=$box/rbin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
export as=\$1 top=\$\$
shift
exec "\$@"
EOF
	for name in mv ln cp; do
		fake rbin "$name" <<EOF
cut_power
$(type -P "$name") "\$@"
rc=\$?
cut_power
exit \$rc
EOF
	done

	fake rbin chown <<'EOF'
log "$@"
recursive= link= operands=()
for arg; do
	case $arg in
	-R | --recursive) recursive=1 ;;
	-h | --no-dereference) link=1 ;;
	-*) ;;
	*) operands+=("$arg") ;;
	esac
done
need_root
spec=${operands[0]} user=${operands[0]%%:*} group=
[[ $spec == *:* ]] && group=${spec#*:}
[[ $spec == *: ]] && group=$user
for path in "${operands[@]:1}"; do
	[[ -n $recursive || -n $link ]] || path=$(realpath -e "$path") || exit 1
	depth=(-maxdepth 0)
	[[ -n $recursive ]] && depth=()
	while IFS= read -r file; do
		if [[ -n $user ]]; then known "$user"; own "$file" u "$user"; fi
		if [[ -n $group ]]; then known "$group"; own "$file" g "$group"; fi
	done < <(find "$path" "${depth[@]}")
done
EOF
	fake rbin chgrp <<'EOF'
args=()
for arg; do
	[[ $arg != -* && -z ${done:-} ]] && arg=:$arg done=1
	args+=("$arg")
done
exec "$box/rbin/chown" "${args[@]}"
EOF
	fake rbin install <<'EOF'
log "$@"
args=() operands=() user= group= folder= target=
while (($#)); do
	case $1 in
	-o | --owner) user=$2; shift ;;
	--owner=*) user=${1#*=} ;;
	-o*) user=${1#-o} ;;
	-g | --group) group=$2; shift ;;
	--group=*) group=${1#*=} ;;
	-g*) group=${1#-g} ;;
	-t) target=$2 args+=("$1" "$2"); shift ;;
	--) shift; operands+=("$@"); break ;;
	--*) [[ $1 == --directory ]] && folder=1; args+=("$1") ;;
	-*)
		[[ $1 =~ ^-[a-zA-Z]*d ]] && folder=1
		args+=("$1")
		if [[ $1 == *[mS] ]]; then args+=("$2"); shift; fi
		;;
	*) operands+=("$1") ;;
	esac
	shift
done
if [[ -n $user$group ]]; then need_root; fi
"$real_install" "${args[@]}" -- "${operands[@]}" || exit
made=("${operands[@]}")
if [[ -z $folder ]]; then
	if [[ -z $target ]]; then target=${operands[-1]}; unset 'made[-1]'; fi
	for i in "${!made[@]}"; do
		file=$target
		[[ -d $target ]] && file=$target/${made[i]##*/}
		made[i]=$file
	done
fi
for path in "${made[@]}"; do
	if [[ -n $user ]]; then known "$user"; own "$path" u "$user"; fi
	if [[ -n $group ]]; then known "$group"; own "$path" g "$group"; fi
done
EOF

	fake rbin systemctl <<'EOF'
log "$@"
cut_power
now= words=()
for arg; do
	case $arg in
	--now) now=1 ;;
	-*) ;;
	*) words+=("$arg") ;;
	esac
done
verb=${words[0]:-} unit=$server/etc/systemd/system/researchd.service
case $verb in
daemon-reload | start | stop | restart | try-restart | reload-or-restart | enable | disable | reset-failed) need_root ;;
esac
if [[ $verb == daemon-reload ]]; then
	if [[ -e $unit ]]; then cp "$unit" "$state/loaded"; fi
	exit 0
fi
name=${words[1]:-}
if [[ ${name%.service} != researchd || ! -e $unit ]]; then
	echo "Unit $name could not be found." >&2
	exit 5
fi
start() {
	[[ -e $state/loaded ]] || cp "$unit" "$state/loaded"
	local version=broken
	: >"$state/running"
	if [[ -x $server/opt/kharo/current/researchd ]]; then
		version=$(head -n 1 "$server/opt/kharo/current/researchd" | cut -d ' ' -f 2)
	fi
	echo "$(<"$state/clock") $version" >>"$state/starts"
	if [[ -e $state/ready/$version && $(<"$state/ready/$version") == refuses ]]; then
		echo "Job for researchd.service failed." >&2
		return 1
	fi
	echo "$version" >"$state/running"
	cat "$state/clock" >"$state/started"
}
case $verb in
restart | reload-or-restart) start ;;
start) [[ -s $state/running ]] || start ;;
try-restart) [[ ! -s $state/running ]] || start ;;
stop) : >"$state/running" ;;
enable)
	if grep -q '^WantedBy=multi-user.target' "$unit"; then
		: >"$state/enabled"
	else
		echo "The unit files have no installation config." >&2
	fi
	[[ -z $now || -s $state/running ]] || start
	;;
is-active) [[ -s $state/running ]] ;;
esac
EOF
	fake rbin journalctl <<'EOF'
log "$@"
echo "researchd: object store unavailable"
EOF
}

fake() { { printf '#!/bin/bash\n. %q\n' "$box/lib"; cat; } | "$real_install" -m 755 /dev/stdin "$box/$1/$2"; }

# --- Sandbox and helpers ---

setup() {
	box=$work/$1
	server=$box/server state=$box/state repo=$box/repo out=$box/out
	mkdir -p "$box"/{cwd,home,tmp} "$state/ready" "$repo" "$server"/{opt/kharo/releases,etc/kharo,etc/systemd/system,srv/market,home/deploy,tmp}
	echo 0 >"$state/clock"
	: >"$state/calls"
	: >"$state/owners"
	: >"$state/running"
	: >"$state/starts"
	: >"$out"
	unset "${secret_names[@]}" RESEARCH_PREVIOUS_TOKEN
	local file
	for file in deploy.sh worker.env researchd.service; do
		[[ -f $here/$file ]] || die "infra/research/$file is missing"
	done
	write_fakes

	# As cloud-init leaves it, plus files from an earlier setup.
	echo "OLD=1" >"$server/etc/kharo/worker.secrets"
	echo '[{"company":"old"}]' >"$server/etc/kharo/profiles.json"
	cp "$work/old.duckdb" "$server/srv/market/market.duckdb"
	"$real_install" -d -m 750 "$server/etc/kharo" "$server/srv/market"
	local old
	for old in 600:etc/kharo/worker.secrets 640:etc/kharo/profiles.json 640:srv/market/market.duckdb; do
		"$real_install" -m "${old%%:*}" "$server/${old#*:}" "$box/old"
		mv "$box/old" "$server/${old#*:}"
	done
	(
		. "$box/lib"
		while IFS= read -r file; do
			group=root
			[[ $file == */etc/kharo* || $file == */srv/market* ]] && group=research
			own "$file" u root
			own "$file" g "$group"
		done < <(find "$server" -path "$server/home" -prune -o -print)
	)

	export HOME=$box/home GIT_CONFIG_NOSYSTEM=1
	unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE
	mkdir -p "$repo"/cmd/{researchd,mcp} "$repo/infra/research/harness"
	cp "$here/../../.gitignore" "$repo/.gitignore"
	cp "$here"/{deploy.sh,worker.env,researchd.service} "$repo/infra/research/"
	echo 'module example.invalid/kharo' >"$repo/go.mod"
	echo 'package main' | tee "$repo/cmd/researchd/main.go" >"$repo/cmd/mcp/main.go"
	echo '{"dependencies":{"@deepseek-ai/dsh":"0.3.0-rc.4"}}' >"$repo/infra/research/harness/package.json"
	echo "lockfileVersion: '9.0'" >"$repo/infra/research/harness/pnpm-lock.yaml"
	git -C "$repo" init -q
	git -C "$repo" config user.name test
	git -C "$repo" config user.email test@research.invalid
	commit v0

	host=test@research.invalid test_root=$server endpoint=https://a1b2c.upcloudobjects.com
	wrap=()
	if bwrap --ro-bind / / true 2>/dev/null; then
		wrap=(bwrap --unshare-net --ro-bind / / --dev-bind /dev /dev --bind "$box" "$box")
	fi
}

die() { echo "    $*"; exit 1; }

commit() { # version [repo]
	local dir=${2:-$repo}
	echo "$1" >"$dir/VERSION"
	git -C "$dir" add -A
	git -C "$dir" commit -qm "$1"
	echo $(($(<"$state/clock") + 60000)) >"$state/clock"
}

run_deploy() { # output file, arguments
	local file=$1
	shift
	(
		cd "$box/cwd"
		export PATH="$box/bin:$PATH" TMPDIR=$box/tmp
		unset RESEARCH_HOST RESEARCH_TEST_ROOT RESEARCH_S3_ENDPOINT
		[[ -z $host ]] || export RESEARCH_HOST=$host
		[[ -z $test_root ]] || export RESEARCH_TEST_ROOT=$test_root
		[[ -z $endpoint ]] || export RESEARCH_S3_ENDPOINT=$endpoint
		exec timeout "${limit:-120}" "${wrap[@]}" bash "$repo/infra/research/deploy.sh" "$@"
	) >"$file" 2>&1 </dev/null
	local rc=$?
	cat "$file" >>"$state/output"
	return $rc
}

deploy() {
	run_deploy "$out" "$@"
	status=$?
}

works() {
	deploy "$@"
	[[ $status == 0 ]] || die "$1 ended with $status: $(tail -n 5 "$out")"
}

fails() {
	deploy "$@"
	[[ $status != 0 ]] || die "$1 ended without an error"
	[[ $status != 124 ]] || die "$1 never ended"
	[[ -s $out ]] || die "$1 failed without a message"
}

drops() { # bytes that get through, arguments. The drop stays until the case ends it.
	echo "$1" >"$state/drop"
	fails "${@:2}"
	compgen -G "$state/dropped.*[0-9]" >/dev/null || die "$2 never sent $1 bytes to the server"
}

ship() { # version: commits and deploys it
	commit "$1"
	works app
	runs "$1"
}

# Marks what is on the server now as the good state that a later interruption must not lose.
remember() {
	mkdir -p "$state/good"
	rm -f "$state/good"/*
	cp "$server/etc/kharo/worker.env" "$server/etc/systemd/system/researchd.service" "$state/good/" 2>/dev/null
	readlink "$server/opt/kharo/current" >"$state/good/current"
}
good_settings() {
	cmp -s "$server/etc/kharo/worker.env" "$state/good/worker.env" || die "$1: worker.env is not the one from before the interruption"
	cmp -s "$server/etc/systemd/system/researchd.service" "$state/good/researchd.service" || die "$1: researchd.service is not the one from before the interruption"
	cmp -s "$state/loaded" "$state/good/researchd.service" || die "$1: systemd uses another service file"
}

commit_settings() { # version: commits it with settings of its own
	echo "# $1" >>"$repo/infra/research/worker.env"
	echo "# $1" >>"$repo/infra/research/researchd.service"
	commit "$1"
}

interrupted_app() { # point, version: the server loses power there and starts again
	commit_settings "$2"
	echo "$1" >"$state/cut"
	fails app
	[[ -e $state/cut-done ]] || die "app never got to the point '$1': $(tail -n 5 "$out")"
	rm -f "$state"/cut "$state"/cut-*
	: >"$state/running"
	rm -f "$state/loaded"
	if [[ ! -e $state/enabled ]]; then return; fi
	as=root PATH=$box/rbin:$PATH "$box/rbin/systemctl" start researchd >/dev/null 2>&1 || :
}

says() { grep -qiE -- "$1" "$out" || die "the output does not say /$1/: $(tail -n 5 "$out")"; }
called() { grep -qE -- "$1" "$state/calls"; }
no_contact() { ! called '^local (ssh|rsync|scp) ' || die "it contacted the server: $(grep -m 1 -E '^local (ssh|rsync|scp) ' "$state/calls")"; }

current() { [[ ! -e $server/opt/kharo/current ]] || head -n 1 "$server/opt/kharo/current/researchd" | cut -d ' ' -f 2; }
runs() {
	[[ $(<"$state/running") == "$1" ]] || die "'$(<"$state/running")' is running, want '$1'"
	[[ $(current) == "$1" ]] || die "current is '$(current)', want '$1'"
}
releases() { ls "$server/opt/kharo/releases" | grep -v lock; }
versions() {
	local name
	for name in $(releases); do
		head -n 1 "$server/opt/kharo/releases/$name/researchd" | cut -d ' ' -f 2
	done | sort | xargs
}

owner() {
	local id
	id=$(. "$box/lib"; key "$1")
	awk -v id="$id" -v u=deploy -v g=deploy '$1 == id && $2 == "u" { u = $3 } $1 == id && $2 == "g" { g = $3 } END { print u ":" g }' "$state/owners"
}
mode() { stat -c %a "$1"; }
# Fails if a file in a folder that belongs to root was made without sudo.
from_root() { [[ $(owner "$1") == root:* ]] || die "${1#"$server"} belongs to $(owner "$1"), want root"; }
research_may() { # r, w or x, path
	local path bits owned
	path=$(realpath -e "$2") || die "${2#"$server"} is missing"
	owned=$(owner "$path") bits=$((8#$(mode "$path")))
	local mask=$(($([[ $1 == r ]] && echo 4 || { [[ $1 == w ]] && echo 2 || echo 1; })))
	if [[ $owned == research:* ]]; then
		(((bits >> 6) & mask))
	elif [[ $owned == *:research ]]; then
		(((bits >> 3) & mask))
	else
		((bits & mask))
	fi
}
readable_only() {
	research_may r "$1" || die "research cannot read ${1#"$server"}: $(owner "$1") $(mode "$1")"
	! research_may w "$1" || die "research can change ${1#"$server"}: $(owner "$1") $(mode "$1")"
}

live() { # everything the running service depends on
	local file
	echo "current $(readlink -f "$server/opt/kharo/current")"
	echo "running $(<"$state/running")"
	for file in etc/kharo/{worker.env,worker.secrets,profiles.json} etc/systemd/system/researchd.service srv/market/market.duckdb; do
		[[ -e $server/$file ]] || continue
		echo "$file $(sha256sum <"$server/$file") $(mode "$server/$file") $(owner "$server/$file")"
	done
	if [[ -e $server/opt/kharo/current ]]; then
		(cd -P "$server/opt/kharo/current" && find . -type f -exec sha256sum {} + | sort)
	fi
	return 0
}
unchanged() { # live state before
	local after
	after=$(live)
	[[ $after == "$1" ]] || die "the server changed: $(diff <(echo "$1") <(echo "$after") | head -n 6)"
}

export_secrets() {
	export MARKET_DATABASE_URL='postgresql://research@/market?host=/var/run/postgresql&x=Zq1CoreDatabaseUrl7'
	export KHARO_ADMIN_SESSION='  "Zq2CoreAdminSessio7"  two  '\''spaces'\''  '
	# shellcheck disable=SC2016
	export RESEARCH_TOKEN='$HOME ${PATH} $$ \n \\ \" Zq3CoreResearchTok7 $(id) `id` \'
	export RESEARCH_S3_ACCESS_KEY='#Zq4CoreStorageAcce7;=%n%h!*?[a]~'
	export RESEARCH_S3_SECRET_KEY="'Zq5CoreStorageSecr7'\\''\"\$x\"'"
	export DEEPSEEK_API_KEY='åäö|&<>(){}^Zq6CoreDeepseekKey7	tab'
}

# Reads a file as systemd reads an EnvironmentFile, from parse_env_file in its env-file.c.
declare -A parsed
systemd_env() {
	parsed=()
	local c state=pre_key name= value= spaces=
	while IFS= read -r -N 1 c; do
		case $state in
		pre_key)
			case $c in
			'#' | ';') state=comment ;;
			[$' \t\r\n']) ;;
			*) state=key name=$c ;;
			esac
			;;
		comment) [[ $c != $'\n' ]] || state=pre_key ;;
		key)
			case $c in
			$'\n') state=pre_key ;;
			=) state=pre_value value= spaces= ;;
			*) name+=$c ;;
			esac
			;;
		pre_value | value)
			case $c in
			$'\n') parsed[$name]=$value state=pre_key ;;
			\\) value+=$spaces spaces= state=escape ;;
			[$' \t\r']) [[ $state == pre_value ]] || spaces+=$c ;;
			*)
				if [[ $state == pre_value && $c == "'" ]]; then
					state=single
				elif [[ $state == pre_value && $c == '"' ]]; then
					state=double
				else
					value+=$spaces$c spaces= state=value
				fi
				;;
			esac
			;;
		escape)
			state=value
			[[ $c == $'\n' ]] || value+=$c
			;;
		single) if [[ $c == "'" ]]; then state=pre_value; else value+=$c; fi ;;
		double)
			case $c in
			'"') state=pre_value ;;
			\\) state=double_escape ;;
			*) value+=$c ;;
			esac
			;;
		double_escape)
			state=double
			case $c in
			'"' | \\ | '`' | '$') value+=$c ;;
			$'\n') ;;
			*) value+=\\$c ;;
			esac
			;;
		esac
	done <"$1"
	if [[ $state != pre_key && $state != comment && $state != key ]]; then parsed[$name]=$value; fi
}

# Runs after every case. A value may be on the server only in its own file, and nowhere on this side.
no_leaks() {
	local marker shift_ file
	local patterns=()
	for marker in "${markers[@]}"; do
		patterns+=(-e "$marker")
		for shift_ in 0 1 2; do
			patterns+=(-e "$(printf %s "${marker:shift_:15}" | base64)")
		done
	done
	! grep -qF "${patterns[@]}" "$state/calls" || die "a private value is in a command argument: $(grep -F "${patterns[@]}" "$state/calls" | cut -d ' ' -f 1-2 | sort -u | xargs)"
	! grep -qF "${patterns[@]}" "$state/output" 2>/dev/null || die "a private value is in the output"
	while IFS= read -r file; do
		case $file in
		"$server/etc/kharo/worker.secrets" | "$server/etc/kharo/profiles.json") ;;
		"$server"/*)
			# Only a dropped connection can leave a part behind.
			[[ -e $state/drop && $(mode "$file") == *00 ]] || die "a private value is left in ${file#"$server"}"
			;;
		*) die "a private value is left on this computer in ${file#"$box"}" ;;
		esac
	done < <(grep -rlF "${patterns[@]}" "$server" "$box/tmp" "$box/home" "$repo" 2>/dev/null)
}

# --- app ---

test_app_installs_a_release() {
	commit v1
	works app
	runs v1
	local link release sha name
	link=$server/opt/kharo/current
	[[ -L $link ]] || die "current is not a link"
	release=$(readlink -f "$link")
	[[ ${release%/*} == "$server/opt/kharo/releases" ]] || die "current points at $release"
	name=${release##*/}
	sha=$(git -C "$repo" rev-parse HEAD)
	[[ $name =~ ^2026-?12-?26.*-([0-9a-f]{7,40})$ && $sha == "${BASH_REMATCH[1]}"* ]] || die "the release is named $name, want <time>-<commit>"
	[[ $(releases) == "$name" ]] || die "releases holds $(releases | xargs)"
	called '^server curl .*8790/ready' || die "it never asked /ready"
	[[ -e $state/enabled ]] || die "the service does not start after a reboot"
	from_root "$link"
	from_root "$server/opt/kharo/releases/$name"
}

test_app_builds_for_the_server() {
	commit v1
	works app
	local file package
	for file in researchd:cmd/researchd kharo-mcp:cmd/mcp; do
		package=${file#*:} file=$server/opt/kharo/current/${file%%:*}
		[[ $(head -n 1 "$file") == "$package v1 CGO=0 linux/amd64 trimpath=yes" ]] || die "${file##*/} was built as: $(head -n 1 "$file" | cut -c 1-100)"
	done
}

test_app_programs_work_for_research_with_a_strict_umask() {
	commit v1
	umask 077
	works app
	umask 022
	local release path
	release=$(readlink -f "$server/opt/kharo/current")
	for path in researchd kharo-mcp harness/node_modules/.bin/dsh; do
		research_may x "$release/$path" || die "research cannot run $path: $(owner "$(realpath "$release/$path")") $(mode "$(realpath "$release/$path")")"
		[[ $(realpath "$release/$path") == "$release"/* ]] || die "$path points outside the release"
	done
	while IFS= read -r path; do
		readable_only "$path"
		[[ ! -d $path ]] || research_may x "$path" || die "research cannot enter ${path#"$server"}"
	done < <(find "$release" ! -type l)
}

test_app_sends_settings_and_service() {
	commit v1
	works app
	local env=$server/etc/kharo/worker.env unit=$server/etc/systemd/system/researchd.service source=$here/worker.env
	[[ -f $env && -f $unit ]] || die "worker.env or researchd.service was not sent"
	[[ $(grep -c '^RESEARCH_S3_ENDPOINT=' "$env") == 1 ]] || die "worker.env does not have one storage address"
	grep -qxF "RESEARCH_S3_ENDPOINT=$endpoint" "$env" || die "the storage address is $(grep '^RESEARCH_S3_ENDPOINT=' "$env")"
	settings() { grep -E '^[A-Z]' "$1" | grep -v '^RESEARCH_S3_ENDPOINT=' | sort; }
	diff <(settings "$source") <(settings "$env") >/dev/null || die "other settings changed on the way"
	cmp -s "$here/researchd.service" "$unit" || die "the service file changed on the way"
	cmp -s "$unit" "$state/loaded" || die "systemd still uses the old service file"
	from_root "$env"
	from_root "$unit"
	! research_may w "$env" || die "research can change worker.env"
	[[ $(mode "$unit") == 644 ]] || die "researchd.service has mode $(mode "$unit"), want 644"

	# A later version brings new settings with it.
	echo 'KHARO_LOCAL_CASES_TEST=1' >>"$repo/infra/research/worker.env"
	echo '# new' >>"$repo/infra/research/researchd.service"
	ship v2
	grep -qx 'KHARO_LOCAL_CASES_TEST=1' "$env" || die "new settings were not sent"
	cmp -s "$repo/infra/research/researchd.service" "$state/loaded" || die "systemd did not load the new service file"
}

test_app_needs_the_storage_address() {
	commit v1
	local before
	before=$(live)
	endpoint=
	fails app
	says RESEARCH_S3_ENDPOINT
	unchanged "$before"
	[[ -z $(releases) ]] || die "it made a release anyway"
}

test_app_leaves_the_checkout_clean() {
	commit v1
	works app
	[[ -z $(git -C "$repo" status --porcelain) ]] || die "it left $(git -C "$repo" status --porcelain | xargs)"
	[[ -z $(ls -A "$box/tmp") ]] || die "it left $(ls -A "$box/tmp" | xargs) in TMPDIR"
	[[ ! -e $repo/infra/research/harness/node_modules ]] || die "it installed the harness in the checkout"
}

test_app_refuses_uncommitted_changes() {
	ship v1
	local before kind
	before=$(live)
	for kind in changed staged untracked; do
		: >"$state/calls"
		case $kind in
		changed) echo '// x' >>"$repo/cmd/mcp/main.go" ;;
		staged) echo '// x' >>"$repo/cmd/mcp/main.go"; git -C "$repo" add -A ;;
		untracked) echo 'package main' >"$repo/cmd/mcp/extra.go" ;;
		esac
		fails app
		says 'commit'
		no_contact
		unchanged "$before"
		git -C "$repo" reset -q --hard
		git -C "$repo" clean -qfd
	done
}

test_app_failed_build_changes_nothing() {
	ship v1
	local before listed tool
	before=$(live) listed=$(releases)
	commit v2
	for tool in go pnpm; do
		: >"$state/$tool-fails"
		fails app
		rm "$state/$tool-fails"
		unchanged "$before"
		[[ $(releases) == "$listed" ]] || die "a failed $tool left a release"
	done
}

test_app_waits_for_a_slow_start() {
	ship v1
	commit v2
	echo 50 >"$state/ready/v2"
	works app
	runs v2
}

# The new version must be given up between 55 and 75 seconds after its start.
gave_up_in_time() {
	local waited
	waited=$(awk -v v="$1" '$2 == v { at = $1; next } at != "" { print int(($1 - at) / 1000); exit }' "$state/starts")
	[[ -n $waited ]] || die "the old version was never started again"
	((waited >= 55 && waited <= 75)) || die "it waited $waited seconds, want 60"
}

test_app_puts_the_old_version_back_when_not_ready() {
	ship v1
	local before
	before=$(live)
	commit v2
	echo never >"$state/ready/v2"
	fails app
	runs v1
	unchanged "$before"
	gave_up_in_time v2
	says 'previous|roll|back|old'
}

test_app_gives_up_in_time_when_ready_answers_slowly() {
	ship v1
	commit v2
	echo slow >"$state/ready/v2"
	fails app
	runs v1
	gave_up_in_time v2
}

test_app_puts_the_old_version_back_when_it_cannot_start() {
	ship v1
	commit v2
	echo refuses >"$state/ready/v2"
	fails app
	runs v1
}

test_app_puts_the_old_settings_back() {
	ship v1
	local before
	before=$(live)
	echo '# new' >>"$repo/infra/research/worker.env"
	echo '# new' >>"$repo/infra/research/researchd.service"
	commit v2
	echo never >"$state/ready/v2"
	endpoint=https://wrong.upcloudobjects.com
	fails app
	unchanged "$before"
	cmp -s "$server/etc/systemd/system/researchd.service" "$state/loaded" || die "systemd still uses the new service file"
}

test_app_first_deploy_fails() {
	commit v1
	echo never >"$state/ready/v1"
	fails app
	says 'no (previous|older|earlier)'
	[[ ! -e $server/opt/kharo/current && ! -L $server/opt/kharo/current ]] || die "current points at a version that never worked"
	[[ ! -s $state/running ]] || die "the broken version is still running"
	ship v2
}

test_app_copy_that_stops_halfway() {
	ship v1
	ship v2
	local before starts
	before=$(live) starts=$(wc -l <"$state/starts")
	commit v3
	drops 100000 app
	unchanged "$before"
	[[ $(wc -l <"$state/starts") == "$starts" ]] || die "it restarted the service"
	rm "$state/drop"
	# The part that arrived is not a version to go back to, and the next deploy works.
	works rollback
	runs v1
	ship v4
}

test_app_unreachable_server() {
	ship v1
	local before
	before=$(live)
	commit v2
	: >"$state/unreachable"
	fails app
	unchanged "$before"
}

test_app_keeps_three_versions() {
	local version
	for version in v1 v2 v3 v4 v5; do ship "$version"; done
	[[ $(versions) == "v3 v4 v5" ]] || die "releases holds $(versions), want v3 v4 v5"
}

test_app_never_removes_the_running_version() {
	ship v1
	ship v2
	ship v3
	works rollback
	works rollback
	runs v1
	local version
	for version in v4 v5; do
		commit "$version"
		echo never >"$state/ready/$version"
		fails app
		runs v1
		[[ -x $server/opt/kharo/current/harness/node_modules/.bin/dsh ]] || die "parts of the running version are gone"
	done
	ship v6
	(($(releases | wc -l) <= 3)) || die "releases holds $(versions)"
}

test_app_second_deploy_stops() {
	ship v1
	git clone -q "$repo" "$box/other"
	git -C "$box/other" config user.name test
	git -C "$box/other" config user.email test@research.invalid
	commit v2
	commit v3 "$box/other"
	: >"$state/hold"
	run_deploy "$box/first" app &
	local first=$! i
	for ((i = 0; i < 600; i++)); do
		[[ ! -e $state/held ]] || break
		"$real_sleep" 0.05
	done
	# Another checkout with its own home, so only a lock on the server can stop it.
	(
		repo=$box/other limit=30 HOME=$box/other-home
		mkdir "$HOME"
		fails app
		says 'another|already|running|progress|lock'
	)
	local second=$?
	local during
	during=$(current)
	rm "$state/hold"
	wait "$first"
	local first_status=$?
	[[ -e $state/held ]] || die "the first deploy never copied with rsync"
	[[ $second == 0 ]] || die "the second deploy did not stop"
	[[ $during == v1 ]] || die "the second deploy switched to $during"
	[[ $first_status == 0 ]] || die "the first deploy ended with $first_status: $(tail -n 5 "$box/first")"
	runs v2
	[[ $(versions) == "v1 v2" ]] || die "releases holds $(versions)"
	repo=$box/other
	works app
	runs v3
}

# --- The server restarts during app ---
# The points: worker.env is new, the service file is new, current has moved, the first question to /ready.

test_interrupted_app_then_a_failed_app() {
	ship v1
	remember
	local before point
	before=$(live)
	for point in settings service current started; do
		interrupted_app "$point" "cut-$point"
		commit_settings "bad-$point"
		echo never >"$state/ready/bad-$point"
		fails app
		[[ $(<"$state/running") == v1 && $(current) == v1 ]] || die "$point: '$(<"$state/running")' is running and current is '$(current)', want v1"
		good_settings "$point"
		unchanged "$before"
		# Neither the interrupted nor the failed version is one to go back to.
		fails rollback
		unchanged "$before"
	done
}

test_interrupted_app_then_a_good_app() {
	ship v1
	local previous=v1 point
	for point in settings service current started; do
		remember
		interrupted_app "$point" "cut-$point"
		commit_settings "good-$point"
		works app
		runs "good-$point"
		cmp -s "$repo/infra/research/researchd.service" "$state/loaded" || die "$point: the new service file is not in use"
		grep -qx "# good-$point" "$server/etc/kharo/worker.env" || die "$point: the new settings are not in use"
		works rollback
		[[ $(current) == "$previous" ]] || die "$point: rollback went to $(current), want $previous"
		runs "$previous"
		# Forward again, so the next round has this version as its previous one.
		ship "next-$point"
		previous=next-$point
	done
}

test_interrupted_twice_then_a_failed_app() {
	ship v1
	remember
	local before pair
	before=$(live)
	# The last two: the second cut comes while the good settings are being put back.
	for pair in "settings started" "current settings" "started started" "service restoring" "started restoring"; do
		interrupted_app "${pair% *}" "first-${pair/ /-}"
		interrupted_app "${pair#* }" "second-${pair/ /-}"
		commit_settings "bad-${pair/ /-}"
		echo never >"$state/ready/bad-${pair/ /-}"
		fails app
		[[ $(current) == v1 ]] || die "$pair: current is '$(current)', want v1"
		good_settings "$pair"
		unchanged "$before"
	done
}

test_interrupted_while_the_old_version_is_put_back() {
	ship v1
	remember
	local before
	before=$(live)
	echo never >"$state/ready/v2"
	interrupted_app restoring v2
	commit_settings v3
	echo never >"$state/ready/v3"
	fails app
	good_settings restoring
	unchanged "$before"
	fails rollback
	ship v4
}

interrupted_first_app() { # point
	remember
	interrupted_app "$1" v1
	commit_settings v2
	echo never >"$state/ready/v2"
	fails app
	[[ ! -e $server/opt/kharo/current && ! -L $server/opt/kharo/current ]] || die "current points at '$(current)', which never worked"
	[[ ! -s $state/running ]] || die "'$(<"$state/running")' is running, but never worked"
	ship v3
	fails rollback
	says 'no (previous|older|earlier)'
	runs v3
}
test_interrupted_first_app_at_the_settings() { interrupted_first_app settings; }
test_interrupted_first_app_at_the_service_file() { interrupted_first_app service; }
test_interrupted_first_app_at_current() { interrupted_first_app current; }
test_interrupted_first_app_at_the_start() { interrupted_first_app started; }

test_interrupted_first_app_then_a_good_app() {
	remember
	interrupted_app started v1
	ship v2
	fails rollback
	says 'no (previous|older|earlier)'
	runs v2
}

# With two proven versions either one is a fair answer, but never the interrupted one.
interrupted_app_then_rollback() { # point
	ship v1
	ship v2
	remember
	interrupted_app "$1" v3
	deploy rollback
	[[ $(current) == v[12] ]] || die "current is '$(current)', want v1 or v2: $(tail -n 5 "$out")"
	runs "$(current)"
	good_settings "$1"
}
test_interrupted_app_then_rollback_at_the_settings() { interrupted_app_then_rollback settings; }
test_interrupted_app_then_rollback_at_the_service_file() { interrupted_app_then_rollback service; }
test_interrupted_app_then_rollback_at_current() { interrupted_app_then_rollback current; }
test_interrupted_app_then_rollback_at_the_start() { interrupted_app_then_rollback started; }

test_interrupted_app_then_rollback_to_the_only_version() {
	ship v1
	remember
	local before
	before=$(live)
	interrupted_app started v2
	deploy rollback
	runs v1
	good_settings started
	unchanged "$before"
}

# --- rollback ---

test_rollback_goes_to_the_previous_version() {
	ship v1
	ship v2
	ship v3
	works rollback
	runs v2
	works rollback
	runs v1
	local before starts
	before=$(live) starts=$(wc -l <"$state/starts")
	fails rollback
	says 'no (previous|older|earlier)'
	unchanged "$before"
	[[ $(wc -l <"$state/starts") == "$starts" ]] || die "it restarted the service"
}

test_rollback_skips_a_failed_version() {
	ship v1
	ship v2
	commit v3
	echo never >"$state/ready/v3"
	fails app
	works rollback
	runs v1
}

test_rollback_without_any_version() {
	local before
	before=$(live)
	fails rollback
	says 'no (previous|older|earlier)'
	unchanged "$before"
}

# --- secrets ---

test_secrets_keep_every_character() {
	rm "$server/etc/kharo/worker.secrets"
	export_secrets
	works secrets
	systemd_env "$server/etc/kharo/worker.secrets"
	local name
	for name in "${secret_names[@]}"; do
		[[ -n ${parsed[$name]+set} ]] || die "$name is not in worker.secrets"
		[[ ${parsed[$name]} == "${!name}" ]] || die "systemd would read another value for $name"
	done
}

test_secrets_owner_and_mode() {
	export_secrets
	works secrets
	local file=$server/etc/kharo/worker.secrets
	[[ $(owner "$file") == root:root ]] || die "worker.secrets belongs to $(owner "$file"), want root:root"
	[[ $(mode "$file") == 600 ]] || die "worker.secrets has mode $(mode "$file"), want 600"
	! grep -q OLD "$file" || die "the old secrets are still there"
	[[ $(ls -A "$server/etc/kharo" | xargs) == "profiles.json worker.secrets" ]] || die "/etc/kharo holds $(ls -A "$server/etc/kharo" | xargs)"
}

test_secrets_sends_only_the_known_names() {
	export_secrets
	export UPCLOUD_TOKEN=other POSTGRES_PASSWORD=other
	works secrets
	systemd_env "$server/etc/kharo/worker.secrets"
	local name
	for name in "${!parsed[@]}"; do
		[[ " ${secret_names[*]} RESEARCH_PREVIOUS_TOKEN " == *" $name "* ]] || die "it sent $name"
	done
	[[ -z ${parsed[RESEARCH_PREVIOUS_TOKEN]:-} ]] || die "it made up a previous token"
}

test_secrets_previous_token_is_optional() {
	export_secrets
	export RESEARCH_PREVIOUS_TOKEN='Zq7CorePreviousTok7 "$x"'
	works secrets
	systemd_env "$server/etc/kharo/worker.secrets"
	[[ ${parsed[RESEARCH_PREVIOUS_TOKEN]:-} == "$RESEARCH_PREVIOUS_TOKEN" ]] || die "the previous token is not in worker.secrets"
	unset RESEARCH_PREVIOUS_TOKEN
	works secrets
	systemd_env "$server/etc/kharo/worker.secrets"
	[[ -z ${parsed[RESEARCH_PREVIOUS_TOKEN]:-} ]] || die "the retired token is still in worker.secrets"
}

test_secrets_refuse_a_missing_name() {
	local before name kind
	before=$(live)
	for name in "${secret_names[@]}"; do
		for kind in unset empty; do
			export_secrets
			if [[ $kind == unset ]]; then unset "$name"; else export "$name="; fi
			fails secrets
			says "$name"
			unchanged "$before"
		done
	done
}

test_secrets_failure_keeps_the_old_file() {
	local before
	before=$(live)
	export_secrets
	: >"$state/unreachable"
	fails secrets
	unchanged "$before"
	rm "$state/unreachable"
	drops 100 secrets
	unchanged "$before"
}

# --- profiles ---

write_profiles() {
	cat >"$box/cwd/my profiles.json" <<'EOF'
[{"company": "qbim", "ticker": "QBIM", "instrument": 2592, "isin": "SE0025667009", "lang": "sv",
  "queries": ["QBIM AB avtal", "QBIM AB styrelse"], "private": ["Åsa Zq8CorePrivateName7", "O'Neil \"Bo\" $HOME"]}]
EOF
}

test_profiles_are_sent_unchanged() {
	write_profiles
	works profiles "my profiles.json"
	local file=$server/etc/kharo/profiles.json
	cmp -s "$box/cwd/my profiles.json" "$file" || die "the file changed on the way"
	readable_only "$file"
	from_root "$file"
	[[ $(mode "$file") == *0 ]] || die "profiles.json has mode $(mode "$file"), open to everyone"
	[[ $(ls -A "$server/etc/kharo" | xargs) == "profiles.json worker.secrets" ]] || die "/etc/kharo holds $(ls -A "$server/etc/kharo" | xargs)"
}

test_profiles_refuse_invalid_json() {
	local before kind file=$box/cwd/bad.json
	before=$(live)
	for kind in text cut empty two object missing; do
		write_profiles
		case $kind in
		text) echo 'Zq8CorePrivateName7 is not JSON' >"$file" ;;
		cut) head -c 180 "$box/cwd/my profiles.json" >"$file" ;;
		empty) : >"$file" ;;
		two) cat "$box/cwd/my profiles.json" "$box/cwd/my profiles.json" >"$file" ;;
		object) echo '{"private": ["Zq8CorePrivateName7"]}' >"$file" ;;
		missing) rm "$file" ;;
		esac
		deploy profiles bad.json
		[[ $status != 0 ]] || die "it accepted a bad file: $kind"
		unchanged "$before"
	done
}

test_profiles_failure_keeps_the_old_file() {
	local before
	before=$(live)
	write_profiles
	: >"$state/unreachable"
	fails profiles "my profiles.json"
	unchanged "$before"
	rm "$state/unreachable"
	drops 200 profiles "my profiles.json"
	unchanged "$before"
}

# --- market ---

test_market_swaps_the_file() {
	cp "$work/new.duckdb" "$box/cwd/new market.duckdb"
	works market "new market.duckdb"
	local file=$server/srv/market/market.duckdb
	cmp -s "$work/new.duckdb" "$file" || die "the file changed on the way"
	readable_only "$file"
	from_root "$file"
	[[ $(ls -A "$server/srv/market") == market.duckdb ]] || die "/srv/market holds $(ls -A "$server/srv/market" | xargs)"
}

test_market_refuses_a_file_duckdb_cannot_open() {
	local before kind file=$box/cwd/bad.duckdb
	before=$(live)
	for kind in text empty cut missing; do
		case $kind in
		text) echo "not a database" >"$file" ;;
		empty) : >"$file" ;;
		cut) head -c 5000 "$work/new.duckdb" >"$file" ;;
		missing) rm "$file" ;;
		esac
		deploy market bad.duckdb
		[[ $status != 0 ]] || die "it accepted a bad file: $kind"
		unchanged "$before"
		[[ $(ls -A "$server/srv/market") == market.duckdb ]] || die "it left $(ls -A "$server/srv/market" | xargs) in /srv/market"
	done
}

test_market_failure_keeps_the_old_file() {
	local before
	before=$(live)
	cp "$work/new.duckdb" "$box/cwd/new.duckdb"
	: >"$state/unreachable"
	fails market new.duckdb
	unchanged "$before"
	rm "$state/unreachable"
	drops 100000 market new.duckdb
	unchanged "$before"
	rm "$state/drop"
	works market new.duckdb
	[[ $(ls -A "$server/srv/market") == market.duckdb ]] || die "/srv/market holds $(ls -A "$server/srv/market" | xargs)"
}

# --- tunnel and usage ---

test_tunnel_opens_the_worker_port_on_loopback() {
	local before
	before=$(live)
	works tunnel
	called '^local ssh .*-L ?(127\.0\.0\.1:)?8790:127\.0\.0\.1:8790( |$)' || die "no forward of 8790: $(grep -m 1 '^local ssh' "$state/calls")"
	! called '^server ' || die "it ran a command on the server"
	unchanged "$before"
}

test_unknown_command_prints_the_usage() {
	local before words
	before=$(live)
	for words in "" bogus --help "profiles" "market"; do
		# shellcheck disable=SC2086
		fails $words
		[[ $status == 2 ]] || die "'$words' ended with $status, want 2"
		says '^usage: '
		no_contact
	done
	unchanged "$before"
	[[ -z $(releases) ]] || die "it made a release"
}

test_host_must_be_set() {
	host= test_root=
	export_secrets
	fails secrets
	says RESEARCH_HOST
	no_contact
}

test_test_folder_is_refused_for_a_real_host() {
	export_secrets
	host=deploy@192.0.2.1
	fails secrets
	says RESEARCH_TEST_ROOT
	no_contact
}

# --- Runner ---

failed=0 count=0
for test in $(compgen -A function test_ | grep -F -- "${1:-test_}"); do
	count=$((count + 1))
	if report=$(setup "$test"; "$test"; no_leaks 2>&1); then
		echo "ok    ${test#test_}"
	else
		failed=$((failed + 1))
		printf 'FAIL  %s\n%s\n' "${test#test_}" "$report"
	fi
done
echo "$((count - failed)) of $count passed"
[[ $failed == 0 && $count != 0 ]]
