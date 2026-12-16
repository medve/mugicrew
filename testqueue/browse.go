package testqueue

const browseMissingRelation = "mugicrew_browse_probe_missing"
const browseMissingError = `ERROR: relation "` + browseMissingRelation + `" does not exist`

const browseFunctions = `
stage_seed() {
  if [[ -e "$dir/seed.sql" ]]; then
    echo 'Using upstream seed.sql'
  else
    echo 'Preparing probe-only startup seed'
    (set -o noclobber; cat "$1" > "$dir/seed.sql")
  fi
  test -s "$dir/seed.sql"
}

read_seed() {
  test ! -L ` + BrowseSeed + ` || return 1
  git show HEAD:` + BrowseSeed + `
}

startup_tail() {
  awk -v phase_file="${1-}" '
    {
      safe = "[redacted line]"
      if (ENVIRON["JWT_SECRET"] != "" && index($0, ENVIRON["JWT_SECRET"])) safe = "[redacted]"
      else if ($0 ~ /^==> Fresh stack/) { phase = "build"; safe = "Corpus startup phase: " phase }
      else if ($0 ~ /^==> Running Flyway/) { phase = "migrations"; safe = "Corpus startup phase: " phase }
      else if ($0 ~ /^==> Ensuring/) { phase = "role"; safe = "Corpus startup phase: " phase }
      else if ($0 ~ /^==> Seeding/) { phase = "seed"; safe = "Corpus startup phase: " phase }
      else if ($0 ~ /^==> Starting PostgREST/) { phase = "PostgREST"; safe = "Corpus startup phase: " phase }
      else if ($0 ~ /^(psql:[^ ]+ )?ERROR:[[:space:]]+relation "` + browseMissingRelation + `" does not exist$/)
        safe = "ERROR: relation \"` + browseMissingRelation + `\" does not exist"
      tail[NR % 40] = safe
    }
    END {
      if (phase_file != "") print "Last Corpus startup phase:", (phase ? phase : "initialization") > phase_file
      for (i = (NR > 40 ? NR - 39 : 1); i <= NR; i++) print tail[i % 40]
    }
  '
}

probe_output() {
  awk '
    tolower($0) ~ /bearer|token=/ || /eyJ[A-Za-z0-9_-]*[.][A-Za-z0-9_-]+[.][A-Za-z0-9_-]+/ {
      print "[redacted line]"
      next
    }
    ENVIRON["JWT_SECRET"] != "" && index($0, ENVIRON["JWT_SECRET"]) {
      print "[redacted]"
      next
    }
    { print }
  '
}
`

// search-local prints credentials. Keep only fixed diagnostic text from its
// last 40 lines, and publish the disposable service to a random loopback port.
const BrowseStack = `set -euo pipefail
umask 077
` + browseFunctions + `
git ls-files --error-unmatch -- ` + BrowseProbe + ` >/dev/null
test ! -L ` + BrowseProbe + `
project=$(openssl rand -hex 10)
work=$(mktemp -d)
dir="$work/apps/caselaw-corpus-api-e2e"
export COMPOSE_PROJECT_NAME="browse-$project"
export CASELAW_API_DB_E2E_IMAGE_PREFIX="$COMPOSE_PROJECT_NAME"
export HOST_PROJECT_PATH="$work" CORPUS_API_PORT=127.0.0.1:0
started=false
expected_failure=false
cleanup() {
  status=$?
  if "$started"; then
    if ! bash "$dir/search-local.sh" down >/dev/null 2>&1; then
      echo "cleanup failed: $COMPOSE_PROJECT_NAME"
      status=2
    elif ! containers=$(docker ps -aq --filter "label=com.docker.compose.project=$COMPOSE_PROJECT_NAME" 2>/dev/null) || [[ -n "$containers" ]]; then
      echo "cleanup could not confirm an empty project: $COMPOSE_PROJECT_NAME"
      status=2
    else
      echo 'Browse fixture containers remaining: 0'
      if "$expected_failure" && [[ $status == 1 ]]; then
        # The queue passes this check only for the verified negative result.
        echo 'Expected missing-relation startup exit: 1'
        status=0
      fi
    fi
  fi
  rm -rf "$work" || status=2
  exit "$status"
}
trap cleanup EXIT
git -C "$1" archive "$2" | tar -xp -C "$work"
echo "Corpus $2 project $COMPOSE_PROJECT_NAME"
[[ ! -L "$work/apps" && ! -L "$dir" && -f "$dir/search-local.sh" && ! -L "$dir/search-local.sh" && ! -L "$dir/seed.sql" ]]
if [[ ! -e "$dir/seed.sql" ]]; then
  read_seed > "$work/seed.sql"
  if [[ "$0" == browse-missing-relation ]]; then
    printf "\nSELECT '` + browseMissingRelation + `'::regclass;\n" >> "$work/seed.sql"
  fi
elif [[ "$0" == browse-missing-relation ]]; then
  echo 'Missing-relation control requires a Corpus archive without seed.sql'
  exit 2
fi
stage_seed "$work/seed.sql"
JWT_SECRET=$(openssl rand -hex 32)
export JWT_SECRET
started=true
if bash "$dir/search-local.sh" up 2>&1 | startup_tail "$work/startup-phase" > "$work/startup-tail.log"; then
  if [[ "$0" == browse-missing-relation ]]; then
    echo 'Missing-relation startup unexpectedly succeeded'
    exit 2
  fi
  cat "$work/startup-phase"
else
  startup_exit=${PIPESTATUS[0]}
  cat "$work/startup-tail.log"
  echo 'Corpus startup failed'
  if [[ "$0" == browse-missing-relation && $startup_exit == 3 ]] && grep -Fxq '` + browseMissingError + `' "$work/startup-tail.log"; then
    expected_failure=true
  fi
  exit 1
fi
dc=(docker compose -f "$dir/docker-compose.yml" -f "$dir/docker-compose.local.yml")
[[ $(docker inspect -f '{{.State.Status}}:{{.State.ExitCode}}' "$("${dc[@]}" ps -aq api-db)") == exited:0 ]]
addr=$("${dc[@]}" port corpus-api 3000)
[[ $addr =~ ^127\.0\.0\.1:[0-9]+$ ]]
pg=$("${dc[@]}" ps -q postgres)
test -n "$pg"
BROWSE_PROBE_API="http://$addr" BROWSE_PROBE_POSTGRES_CONTAINER="$pg" BROWSE_PROBE_JWT_SECRET="$JWT_SECRET" \
  bash ` + BrowseProbe + ` 2>&1 | probe_output | tee "$work/probe.log"
grep -q '^--- PASS: TestBrowseForwardingProbe ' "$work/probe.log"
grep -Eq ' rows=[1-9][0-9]* ' "$work/probe.log"`

// Exercise the same placement and tail functions with disposable input and
// no Corpus stack. The planted startup stream is never written to disk.
const BrowseControls = `set -euo pipefail
umask 077
` + browseFunctions + `
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
dir="$work/extraction"
mkdir "$dir"
read_seed > "$work/input.sql"
stage_seed "$work/input.sql"
cmp "$work/input.sql" "$dir/seed.sql"
echo 'Missing seed copied byte-identical'
printf '%s\n' 'upstream seed sentinel' > "$work/sentinel.sql"
cp "$work/sentinel.sql" "$dir/seed.sql"
stage_seed "$work/input.sql"
cmp "$work/sentinel.sql" "$dir/seed.sql"
echo 'Upstream seed unchanged'
export JWT_SECRET='synthetic-browse-signing-key'
tail=$(
  {
    echo '==> Fresh stack'
    for ((i = 0; i < 34; i++)); do echo 'synthetic private startup line'; done
    echo '==> Seeding'
    printf 'key is %s\n' "$JWT_SECRET"
    printf '%s\n' 'TOKEN=synthetic' 'Authorization: Bearer synthetic' 'eyJfixture.payload.signature'
    echo '` + browseMissingError + `'
  } | startup_tail
)
expected=$(
  for ((i = 0; i < 34; i++)); do echo '[redacted line]'; done
  printf '%s\n' 'Corpus startup phase: seed' '[redacted]' '[redacted line]' '[redacted line]' '[redacted line]' '` + browseMissingError + `'
)
[[ "$tail" == "$expected" ]]
printf '%s\n' "$tail"
echo 'Startup tail: 40 lines with planted credentials redacted'`
