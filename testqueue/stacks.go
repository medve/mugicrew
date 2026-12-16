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

func StackName(argv []string) string {
	if len(argv) != 6 || argv[0] != "bash" || argv[1] != "-ec" {
		return ""
	}
	switch {
	case argv[2] == WorkerStack && argv[4] == DeliveryWorker && (argv[5] == "integration" || argv[5] == "pacer"):
		return "delivery-worker-integration"
	case argv[2] == BrowseStack && argv[3] == "browse":
		return "browse-probe"
	case argv[2] == BrowseStack && argv[3] == "browse-missing-relation":
		return "browse-missing-relation"
	case argv[2] == BrowseControls && argv[3] == "browse-controls" && argv[4] == BrowseSeed && argv[5] == "placement-and-redaction":
		return "browse-controls"
	case argv[2] == PacerStack && argv[4] == PacerPair:
		return "pacer-pair"
	case argv[2] == PacerStack && argv[4] == PacerUpgrade:
		return "pacer-upgrade"
	}
	return ""
}
