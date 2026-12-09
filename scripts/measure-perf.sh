#!/usr/bin/env bash
# Measures kajo's performance targets against a server with 20 apps:
#   - `kajo status` and non-follow `kajo logs`: under 1 s;
#   - deploy overhead (wall time minus the build step): under 30 s;
#   - the daemon's idle RSS: under 50 MB.
# It deploys 20 copies of examples/hello as perf-01 … perf-20 (re-running
# it redeploys them), then measures. kajo has no app removal yet.
#
# Usage: scripts/measure-perf.sh <context> <ssh-target> [kajo-binary]
# ssh must reach the target as root without a password prompt.
set -euo pipefail

ctx=${1:?usage: measure-perf.sh <context> <ssh-target> [kajo-binary]}
target=${2:?usage: measure-perf.sh <context> <ssh-target> [kajo-binary]}
kajo=${3:-kajo}
apps=20
repo=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

now() { date +%s.%N; }
ms() { awk -v a="$1" -v b="$2" 'BEGIN { printf "%d", (b - a) * 1000 }'; }

"$kajo" context use "$ctx" >/dev/null

# Deploy each copy, stamping every output line to time the build step.
worst_overhead=0
for i in $(seq -w 1 "$apps"); do
	app=perf-$i
	dir=$work/$app
	cp -r "$repo/examples/hello" "$dir"
	sed -i "s/^app: hello$/app: $app/" "$dir/kajo.yaml"
	start=$(now)
	"$kajo" deploy --dir "$dir" 2>&1 | while IFS= read -r line; do printf '%s %s\n' "$(now)" "$line"; done >"$work/$app.log"
	end=$(now)
	grep -q "deployed $app" "$work/$app.log" || { echo "deploy of $app failed:" >&2; cat "$work/$app.log" >&2; exit 1; }
	build_start=$(awk '/==> build web/ { print $1; exit }' "$work/$app.log")
	build_end=$(awk '/built web:/ { print $1; exit }' "$work/$app.log")
	overhead=$(($(ms "$start" "$end") - $(ms "$build_start" "$build_end")))
	echo "deploy $app: total $(ms "$start" "$end") ms, build $(ms "$build_start" "$build_end") ms, overhead $overhead ms"
	((overhead > worst_overhead)) && worst_overhead=$overhead
done

# Slowest of 5 calls each.
slowest() {
	local worst=0 t0 t
	for _ in 1 2 3 4 5; do
		t0=$(now)
		"$@" >/dev/null
		t=$(ms "$t0" "$(now)")
		((t > worst)) && worst=$t
	done
	echo "$worst"
}
status_ms=$(slowest "$kajo" status --json)
logs_ms=$(slowest "$kajo" logs perf-01 --json)

# Idle: no requests to the daemon for 60 s.
sleep 60
rss_kb=$(ssh -o BatchMode=yes "$target" 'ps -o rss= -p "$(systemctl show kajo -p MainPID --value)"')
apps_now=$("$kajo" status --json | grep -c '"app":')

echo
echo "apps on the server: $apps_now"
echo "status (slowest of 5): $status_ms ms (target < 1000)"
echo "logs, non-follow (slowest of 5): $logs_ms ms (target < 1000)"
echo "deploy overhead (worst of $apps): $worst_overhead ms (target < 30000)"
echo "daemon idle RSS: $((rss_kb / 1024)) MB (target < 50)"
