package testqueue

// Each approved local runner owns its fixtures from startup through teardown.
// The command and both input revisions are part of the existing queue identity.
const PacerPair = "scripts/local/pacer-paired-http.sh"
const PacerUpgrade = "scripts/local/pacer-upgrade-in-place.sh"
const BrowseProbe = "apps/billing-quota-gate/scripts/run-browse-probe.sh"
const BrowseSeed = "apps/billing-quota-gate/testdata/browse-probe/corpus-startup-seed.sql"
const DeliveryWorker = "apps/billing-delivery-worker/test-integration.sh"

// The Project target owns Compose and cleanup. Pin fixture inputs to this
// checkout and require the actual Go tests even when the runner exits zero.
const WorkerStack = `set -euo pipefail
git ls-files --error-unmatch -- "$1" >/dev/null
test ! -L "$1"
unset BILLING_FIXTURE_ROOT BILLING_TEST_GO_IMAGE BILLING_TEST_REPORT_IMAGE PACER_SENDER_LANE
export HOST_PROJECT_PATH="$PWD"
prefix=$(openssl rand -hex 10)
export CASELAW_API_DB_E2E_IMAGE_PREFIX="worker-$prefix"
log=$(mktemp)
trap 'rm -f "$log"' EXIT
bash "$1" | tee "$log"
if grep -Eq '^[[:space:]]*--- SKIP:' "$log"; then exit 1; fi
grep -q '^--- PASS: TestPGStoreIntegration ' "$log"
grep -q '^--- PASS: TestPlatformRollupSendGuard ' "$log"
if [[ $2 == pacer ]]; then
  grep -q '^[[:space:]]*--- PASS: TestPGStoreIntegration/PacerSnapshotSenderBytes ' "$log"
fi`

const PacerStack = `set -euo pipefail
git ls-files --error-unmatch -- "$1" >/dev/null
test ! -L "$1"
out=$(mktemp -d)
echo "receipts: $out"
bash "$1" --baseline "$2" --out "$out"
case "$1" in
  ` + PacerPair + `)
    grep -qx paired_http=ok "$out/receipt.txt"
    grep -Fxq "regression_baseline=exit_0 revision=$2" "$out/receipt.txt"
    grep -Fxq "regression_candidate=exit_0 revision=$(git rev-parse HEAD)" "$out/receipt.txt" ;;
  ` + PacerUpgrade + `)
    grep -Fxq "baseline_sha=$2 candidate_sha=$(git rev-parse HEAD)" "$out/receipt.txt"
    grep -q '^upgrade_in_place=ok .* old_client=ok$' "$out/receipt.txt" ;;
  *) exit 2 ;;
esac`

// search-local prints a bearer token. Keep both streams out of receipts,
// mint a private test key and publish only to a random loopback port.
const BrowseStack = `set -euo pipefail
git ls-files --error-unmatch -- ` + BrowseProbe + ` >/dev/null
test ! -L ` + BrowseProbe + `
project=$(openssl rand -hex 10)
work=$(mktemp -d)
dir="$work/apps/caselaw-corpus-api-e2e"
export COMPOSE_PROJECT_NAME="browse-$project"
export CASELAW_API_DB_E2E_IMAGE_PREFIX="$COMPOSE_PROJECT_NAME"
export HOST_PROJECT_PATH="$work" CORPUS_API_PORT=127.0.0.1:0
started=false
cleanup() {
  if "$started"; then
    bash "$dir/search-local.sh" down >/dev/null 2>&1 || { echo "cleanup failed: $COMPOSE_PROJECT_NAME"; exit 1; }
  fi
  rm -rf "$work"
}
trap cleanup EXIT
git -C "$1" archive "$2" | tar -xp -C "$work"
echo "Corpus $2 project $COMPOSE_PROJECT_NAME"
[[ ! -L "$work/apps" && ! -L "$dir" && -f "$dir/search-local.sh" && ! -L "$dir/search-local.sh" && ! -L "$dir/seed.sql" ]]
if [[ ! -e "$dir/seed.sql" ]]; then
  echo "Preparing probe-only startup seed"
  test ! -L ` + BrowseSeed + `
  git show HEAD:` + BrowseSeed + ` > "$dir/seed.sql"
fi
test -s "$dir/seed.sql"
JWT_SECRET=$(openssl rand -hex 32)
export JWT_SECRET
started=true
bash "$dir/search-local.sh" up 2>&1 | awk '
  /^==> Fresh stack/ { phase="build" }
  /^==> Running Flyway/ { phase="migrations" }
  /^==> Ensuring/ { phase="role" }
  /^==> Seeding/ { phase="seed" }
  /^==> Starting PostgREST/ { phase="PostgREST" }
  END { print "Last Corpus startup phase:", phase ? phase : "initialization" }
' || { echo "Corpus startup failed"; exit 1; }
dc=(docker compose -f "$dir/docker-compose.yml" -f "$dir/docker-compose.local.yml")
[[ $(docker inspect -f '{{.State.Status}}:{{.State.ExitCode}}' "$("${dc[@]}" ps -aq api-db)") == exited:0 ]]
addr=$("${dc[@]}" port corpus-api 3000)
[[ $addr =~ ^127\.0\.0\.1:[0-9]+$ ]]
pg=$("${dc[@]}" ps -q postgres)
test -n "$pg"
BROWSE_PROBE_API="http://$addr" BROWSE_PROBE_POSTGRES_CONTAINER="$pg" BROWSE_PROBE_JWT_SECRET="$JWT_SECRET" \
  bash ` + BrowseProbe + ` | tee "$work/probe.log"
grep -q '^--- PASS: TestBrowseForwardingProbe ' "$work/probe.log"
grep -Eq ' rows=[1-9][0-9]* ' "$work/probe.log"`

func StackName(argv []string) string {
	if len(argv) != 6 || argv[0] != "bash" || argv[1] != "-ec" {
		return ""
	}
	switch {
	case argv[2] == WorkerStack && argv[4] == DeliveryWorker && (argv[5] == "integration" || argv[5] == "pacer"):
		return "delivery-worker-integration"
	case argv[2] == BrowseStack:
		return "browse-probe"
	case argv[2] == PacerStack && argv[4] == PacerPair:
		return "pacer-pair"
	case argv[2] == PacerStack && argv[4] == PacerUpgrade:
		return "pacer-upgrade"
	}
	return ""
}
