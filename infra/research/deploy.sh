#!/usr/bin/env bash
# Installs and updates the private research server over SSH: infra/research/deploy.sh <command>
# RESEARCH_HOST is deploy@<ip>. app also needs RESEARCH_S3_ENDPOINT, the s3_endpoint output of infra/tofu-research.
# secrets reads its values from the environment: infra/secrets.sh prod:research infra/research/deploy.sh secrets
set -euo pipefail
shopt -s inherit_errexit

usage() {
	cat >&2 <<'EOF'
usage: deploy.sh app              build and start a new version, or keep the old one if it fails
       deploy.sh secrets          send the secrets
       deploy.sh profiles <file>  send the private profiles
       deploy.sh market <file>    send a DuckDB file
       deploy.sh rollback         go back to the previous version
       deploy.sh tunnel           open 127.0.0.1:8790 on this computer
EOF
	exit 2
}

fail() {
	echo "$*" >&2
	exit 1
}

# One checksum for every file and link in a folder. Runs on both sides.
fingerprint() {
	(
		cd "$1"
		export LC_ALL=C
		find . -type f -print0 | sort -z | xargs -0 sha256sum
		find . -type l -printf '%p %l\n' | sort
	) | sha256sum
}

# --- On the server, as root ---

server() {
	set -euo pipefail
	shopt -s nullglob inherit_errexit
	export LC_ALL=C
	umask 077
	# A lost connection must not stop a switch halfway.
	trap '' HUP PIPE
	# The research user, who runs duckdb below, cannot read the login folder.
	cd /
	root=$1
	shift
	kharo=$root/opt/kharo
	settings=$root/etc/kharo/worker.env
	unit=$root/etc/systemd/system/researchd.service

	say() { echo "$*" >&2 || :; }

	# Two links name a release. current is the one in use.
	# proven is the newest one that was ever ready. Its settings are in use, also after a rollback.
	# So a release newer than proven belongs to a deploy that failed or was interrupted.
	point() {
		ln -sfn "releases/$2" "$kharo/$1.new" && mv -fT "$kharo/$1.new" "$kharo/$1"
	}

	linked() {
		[[ ! -L $1 ]] || basename "$(readlink "$1")"
	}

	unproven() {
		local proven release
		proven=$(linked "$kharo/proven")
		for release in "$kharo"/releases/*; do
			[[ ! ${release##*/} > $proven ]] || echo "$release"
		done
	}

	place() {
		install -m 644 "$1" "$2.new" && mv -fT "$2.new" "$2"
	}

	place_settings() {
		place "$kharo/releases/$1/worker.env" "$settings" && place "$kharo/releases/$1/researchd.service" "$unit"
	}

	restart_and_wait() {
		local deadline
		systemctl restart researchd || return
		deadline=$(($(date +%s) + 60))
		while (($(date +%s) < deadline)); do
			if curl -fso /dev/null -m 6 http://127.0.0.1:8790/ready; then
				return 0
			fi
			sleep 1
		done
		return 1
	}

	start_version() {
		place_settings "$1" &&
			point current "$1" &&
			systemctl daemon-reload &&
			restart_and_wait &&
			systemctl enable researchd &&
			point proven "$1"
	}

	stop_and_clear() {
		[[ ! -e $unit ]] || systemctl stop researchd || return
		rm -f "$kharo/current" "$settings" "$unit" && systemctl daemon-reload
	}

	# Undoes an unproven release. The release goes last, so an interruption here is found and repeated.
	put_back() {
		local current ready=0 release
		current=$(linked "$kharo/current")
		if [[ $current > $(linked "$kharo/proven") ]]; then
			current=$(linked "$kharo/releases/$current/previous")
		fi
		if [[ -z $current ]]; then
			stop_and_clear || fail "going back did not work, the next app or rollback tries again"
			ready=1
			say "there is no previous version, so the service is stopped"
		else
			point current "$current" && place_settings "$(linked "$kharo/proven")" && systemctl daemon-reload ||
				fail "going back did not work, the next app or rollback tries again"
			restart_and_wait || ready=1
			if [[ $ready == 0 ]]; then
				say "the previous version $current is running again"
			else
				say "the previous version $current is back, but it is not ready either"
			fi
		fi
		while IFS= read -r release; do
			rm -rf "$release"
		done < <(unproven)
		return "$ready"
	}

	install_version() {
		local name=$1 current sum i releases
		rm -rf "$kharo"/incoming.*
		incoming=$kharo/incoming.$name
		trap 'rm -rf "$incoming"' EXIT
		if [[ -n $(unproven) ]]; then
			say "an earlier deploy was interrupted"
			put_back || :
		fi
		[[ $name > $(linked "$kharo/proven") ]] || fail "the newest version on the server is from a later time, so check the clock of this computer"
		current=$(linked "$kharo/current")
		echo "${current:+$kharo/releases/$current}"

		# The limit frees the lock after a connection that vanished without closing.
		IFS= read -r -t 3600 sum || exit 1
		[[ $(fingerprint "$incoming") == "$sum" ]] || fail "the copy is not complete, so nothing was changed"

		[[ -z $current ]] || ln -s "../$current" "$incoming/previous"
		mv -T "$incoming" "$kharo/releases/$name"
		# The files must be on disk before a link names them, or a power cut could leave them empty.
		sync -f "$kharo/releases"
		if ! start_version "$name"; then
			say "$name did not start or was not ready within 60 seconds, see journalctl -u researchd on the server"
			put_back || :
			exit 1
		fi
		say "$name is running"

		releases=("$kharo"/releases/*)
		for ((i = 0; i < ${#releases[@]} - 3; i++)); do
			rm -rf "${releases[i]}"
		done
	}

	roll_back() {
		local running older= release
		if [[ -n $(unproven) ]]; then
			say "the last deploy was interrupted, so this goes back to the version before it"
			put_back || exit 1
			return
		fi
		running=$(linked "$kharo/current")
		for release in "$kharo"/releases/*; do
			[[ ${release##*/} < $running ]] && older=${release##*/}
		done
		[[ -n $older ]] || fail "there is no previous version"
		point current "$older"
		restart_and_wait || fail "$older is in use now, but it is not ready, see journalctl -u researchd on the server"
		say "$older is running"
	}

	receive() {
		local target=$1 owner=$2 mode=$3 sum
		new=$target.new
		trap 'rm -f "$new"' EXIT
		rm -f "$new"
		# The checksum comes first, because a lost connection looks like the end of the file.
		IFS= read -r -t 60 sum || fail "nothing arrived, so nothing was changed"
		timeout 3600 cat >"$new" && [[ $(sha256sum <"$new") == "$sum" ]] || fail "the file is not complete, so nothing was changed"
		chown "$owner" "$new"
		chmod "$mode" "$new"
	}

	keep() {
		mv -fT "$new" "${new%.new}"
		say "${new%.new} is in place"
	}

	restart_if_running() {
		[[ -L $kharo/current ]] || return 0
		systemctl try-restart researchd
	}

	receive_secrets() {
		receive "$root/etc/kharo/worker.secrets" root:root 600
		keep
		restart_if_running
	}

	receive_profiles() {
		receive "$root/etc/kharo/profiles.json" root:research 640
		keep
		restart_if_running
	}

	receive_market() {
		receive "$root/srv/market/market.duckdb" root:research 640
		runuser -u research -- duckdb -init /dev/null -readonly "$new" 'SELECT count(*) FROM duckdb_tables()' >/dev/null 2>&1 ||
			fail "DuckDB cannot open the file, so nothing was changed"
		keep
	}

	exec 9>"$kharo/deploy.lock"
	flock -n 9 || fail "another deploy is running on the server"
	"$@"
}

# --- On this computer ---

ssh_options=(-o ServerAliveInterval=15)

quote() {
	local word
	for word; do
		printf " '%s'" "${word//\'/\'\\\'\'}"
	done
}

# The script goes as an argument, so a lost connection cannot cut it short. Data goes through standard input.
on_server() {
	ssh "${ssh_options[@]}" "$RESEARCH_HOST" "sudo -n bash -c$(quote "$(declare -f fail fingerprint server); server \"\$@\"" deploy "$root" "$@")"
}

tmp=
session=
cleanup() {
	# Closes the server's input, then waits until it has released the lock.
	exec 3>&-
	[[ -z $session ]] || wait "$session" || :
	[[ -z $tmp ]] || rm -r "$tmp"
}

app() {
	local endpoint=${RESEARCH_S3_ENDPOINT:-} repo changes commit name release running sum status=0
	[[ -n $endpoint ]] || fail "set RESEARCH_S3_ENDPOINT to the s3_endpoint output of infra/tofu-research"
	[[ $endpoint =~ ^https://[A-Za-z0-9.-]+$ ]] || fail "RESEARCH_S3_ENDPOINT must look like https://<name>"
	repo=$(git -C "$(dirname "${BASH_SOURCE[0]}")" rev-parse --show-toplevel)
	changes=$(git -C "$repo" status --porcelain)
	[[ -z $changes ]] || fail "commit or remove your changes first"
	commit=$(git -C "$repo" rev-parse HEAD)
	name=$(date -u +%Y%m%dT%H%M%SZ)-${commit:0:12}

	trap cleanup EXIT
	tmp=$(mktemp -d)
	release=$tmp/release
	mkdir "$tmp/source" "$release"
	# Everything comes from the commit, even if the checkout changes during the build.
	git -C "$repo" archive "$commit" | tar -x -C "$tmp/source"
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go -C "$tmp/source" build -trimpath -o "$release/researchd" ./cmd/researchd
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go -C "$tmp/source" build -trimpath -o "$release/kharo-mcp" ./cmd/mcp
	cp -r "$tmp/source/infra/research/harness" "$release/harness"
	pnpm --dir "$release/harness" install --frozen-lockfile --ignore-scripts --prod --config.node-linker=hoisted
	cp "$tmp/source/infra/research/researchd.service" "$release/"
	sed "s|^RESEARCH_S3_ENDPOINT=.*|RESEARCH_S3_ENDPOINT=$endpoint|" "$tmp/source/infra/research/worker.env" >"$release/worker.env"
	sum=$(fingerprint "$release")

	# One session holds the lock from here until the new version is ready.
	mkfifo "$tmp/to" "$tmp/from"
	on_server install_version "$name" <"$tmp/to" >"$tmp/from" &
	session=$!
	exec 3>"$tmp/to" 4<"$tmp/from"
	IFS= read -r running <&4 || fail "nothing was changed"

	# Compares content, because every build has new times. Files of the running version are linked, never written to.
	rsync -rlpcz --chmod=u=rwX,go=rX ${running:+"--link-dest=$running"} --rsync-path='sudo -n rsync' -e "ssh ${ssh_options[*]}" \
		"$release/" "$RESEARCH_HOST:$root/opt/kharo/incoming.$name/" || fail "the copy stopped, so nothing was changed"

	trap '' PIPE
	echo "$sum" >&3 || fail "the server closed the connection, so nothing was changed"
	wait "$session" || status=$?
	[[ $status != 255 ]] || fail "the connection was lost, but the server finishes the switch to $name or goes back on its own"
	[[ $status == 0 ]] || fail "the deploy of $name failed"
}

secrets() {
	local name value content= missing=()
	for name in MARKET_DATABASE_URL KHARO_ADMIN_SESSION RESEARCH_TOKEN RESEARCH_S3_ACCESS_KEY RESEARCH_S3_SECRET_KEY DEEPSEEK_API_KEY RESEARCH_PREVIOUS_TOKEN; do
		value=${!name:-}
		if [[ -z $value ]]; then
			[[ $name == RESEARCH_PREVIOUS_TOKEN ]] || missing+=("$name")
			continue
		fi
		# In double quotes systemd reads these four, and only these, after a backslash.
		value=${value//\\/\\\\}
		value=${value//\"/\\\"}
		value=${value//\$/\\\$}
		value=${value//\`/\\\`}
		content+="$name=\"$value\""$'\n'
	done
	[[ ${#missing[@]} == 0 ]] || fail "these secrets are missing: ${missing[*]}"
	{
		printf %s "$content" | sha256sum
		printf %s "$content"
	} | on_server receive_secrets
}

send_file() {
	{
		sha256sum <"$1"
		cat <"$1"
	} | on_server "$2"
}

profiles() {
	# jq can quote the file in its errors.
	jq -es 'length == 1 and (.[0] | type == "array" and all(type == "object"))' <"$1" >/dev/null 2>&1 ||
		fail "$1 is not a JSON list of profiles"
	send_file "$1" receive_profiles
}

case ${1:-} in
app | secrets | rollback | tunnel) [[ $# == 1 ]] || usage ;;
profiles | market) [[ $# == 2 ]] || usage ;;
*) usage ;;
esac

[[ ${RESEARCH_HOST:-} =~ ^[a-z_][a-z0-9_-]*@[A-Za-z0-9][A-Za-z0-9.-]*$ ]] || fail "set RESEARCH_HOST to deploy@<ip>"
root=${RESEARCH_TEST_ROOT:-}
[[ -z $root || $RESEARCH_HOST == test@research.invalid ]] || fail "RESEARCH_TEST_ROOT is only for deploy_test.sh"
if [[ $# == 2 ]]; then
	[[ -f $2 && -r $2 ]] || fail "cannot read $2"
fi

case $1 in
app) app ;;
secrets) secrets ;;
profiles) profiles "$2" ;;
market) send_file "$2" receive_market ;;
rollback) on_server roll_back </dev/null ;;
tunnel) ssh "${ssh_options[@]}" -N -o ExitOnForwardFailure=yes -L 127.0.0.1:8790:127.0.0.1:8790 "$RESEARCH_HOST" ;;
esac
