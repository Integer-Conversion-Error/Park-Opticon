#!/usr/bin/env bash
# Exercise the production health check without contacting production services.
# Set TEST_HEALTH_DATABASE_URL to additionally execute its SQL against a
# disposable PostgreSQL database using temporary tables.
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
test_dir="$(mktemp -d)"
trap 'rm -rf "$test_dir"' EXIT
mkdir -p "$test_dir/bin"

cat > "$test_dir/bin/curl" <<'MOCK'
#!/usr/bin/env bash
[[ "${TEST_HTTP_OK:-yes}" == yes ]]
MOCK

cat > "$test_dir/bin/docker" <<'MOCK'
#!/usr/bin/env bash
if [[ "$1" == inspect ]]; then
  [[ "${TEST_WORKER_RUNNING:-yes}" == yes ]] && printf 'true\n' || printf 'false\n'
  exit 0
fi
if [[ " $* " == *" ps -q alert-worker "* ]]; then
  [[ "${TEST_WORKER_PRESENT:-yes}" == yes ]] && printf 'worker-id\n'
  exit 0
fi
if [[ " $* " == *" exec -T postgres psql "* ]]; then
  query="$(cat)"
  if [[ "${TEST_QUEUE_QUERY_ERROR:-no}" == yes ]]; then exit 1; fi
  if [[ -n "${TEST_HEALTH_DATABASE_URL:-}" ]]; then
    # Exercise the actual captured query with rows that model cancelled,
    # delayed, or failed jobs, rather than duplicating its predicates in a mock.
    {
      cat <<'SQL'
CREATE TEMP TABLE alert_dispatch_jobs (status text, available_at timestamptz, locked_at timestamptz, completed_at timestamptz);
CREATE TEMP TABLE notification_deliveries (status text, available_at timestamptz, locked_at timestamptz, failed_at timestamptz, error_message text);
SQL
      case "${TEST_QUEUE_FIXTURE:-empty}" in
        cancelled) echo "INSERT INTO notification_deliveries (status, failed_at, error_message) VALUES ('failed', now(), 'push device is inactive');" ;;
        owner_changed) echo "INSERT INTO notification_deliveries (status, failed_at, error_message) VALUES ('failed', now(), 'push device owner changed');" ;;
        delayed) echo "INSERT INTO alert_dispatch_jobs (status, available_at) VALUES ('pending', now() - interval '10 minutes');" ;;
        failed) echo "INSERT INTO notification_deliveries (status, failed_at, error_message) VALUES ('failed', now(), 'provider unavailable');" ;;
      esac
      printf '%s\n' "$query"
    } | psql "$TEST_HEALTH_DATABASE_URL" -X -q -A -t -F '|' -v ON_ERROR_STOP=1 -v max_age="${MAX_QUEUE_AGE_SECONDS:-300}"
  else
    printf '%s\n' "${TEST_QUEUE_STATE:-0|0}"
  fi
  exit 0
fi
printf 'Unexpected docker invocation: %s\n' "$*" >&2
exit 1
MOCK

cat > "$test_dir/bin/alert-hook" <<'MOCK'
#!/usr/bin/env bash
printf '%s\n' "$@" > "$TEST_HOOK_OUTPUT"
MOCK
chmod +x "$test_dir/bin/"*
export PATH="$test_dir/bin:$PATH"
export HEALTH_URL='https://api.example.test/health'
export ALERT_HOOK="$test_dir/bin/alert-hook"
export TEST_HOOK_OUTPUT="$test_dir/hook"

run_case() {
  local label="$1" expected_code="$2" expected_text="$3"
  shift 3
  rm -f "$TEST_HOOK_OUTPUT"
  local output code=0
  output="$(env "$@" bash "$script_dir/check-production.sh" 2>&1)" || code=$?
  if [[ "$code" != "$expected_code" || "$output" != *"$expected_text"* ]]; then
    printf 'FAIL %s: expected exit %s and %s; got exit %s: %s\n' "$label" "$expected_code" "$expected_text" "$code" "$output" >&2
    exit 1
  fi
  if [[ "$expected_code" == 1 ]] && [[ ! -s "$TEST_HOOK_OUTPUT" ]]; then
    printf 'FAIL %s: alert hook was not invoked\n' "$label" >&2
    exit 1
  fi
  if [[ "$expected_code" == 0 ]] && [[ -e "$TEST_HOOK_OUTPUT" ]]; then
    printf 'FAIL %s: alert hook was invoked on success\n' "$label" >&2
    exit 1
  fi
  printf 'PASS %s\n' "$label"
}

run_case healthy 0 'checks passed'
run_case api_failure 1 'public HTTPS health check failed' TEST_HTTP_OK=no
run_case invalid_health_url 1 'HEALTH_URL must be an HTTPS /health URL' HEALTH_URL=http://example.test/health
run_case missing_worker 1 'alert worker is not running' TEST_WORKER_PRESENT=no
run_case stopped_worker 1 'alert worker is not running' TEST_WORKER_RUNNING=no
run_case queue_lag 1 '2 alert jobs or deliveries are delayed' TEST_QUEUE_STATE='2|0' TEST_HEALTH_DATABASE_URL=
run_case failed_delivery 1 '1 alert jobs or deliveries failed in the last hour' TEST_QUEUE_STATE='0|1' TEST_HEALTH_DATABASE_URL=
run_case queue_database_error 1 'queue check failed' TEST_QUEUE_QUERY_ERROR=yes
run_case malformed_queue_result 1 'queue check failed' TEST_QUEUE_STATE='bad' TEST_HEALTH_DATABASE_URL=
run_case invalid_threshold 2 'MAX_QUEUE_AGE_SECONDS must be a positive integer' MAX_QUEUE_AGE_SECONDS=0

if [[ -n "${TEST_HEALTH_DATABASE_URL:-}" ]]; then
  run_case inactive_device_cancellation 0 'checks passed' TEST_QUEUE_FIXTURE=cancelled
  run_case changed_owner_cancellation 0 'checks passed' TEST_QUEUE_FIXTURE=owner_changed
  run_case actual_query_lag 1 '1 alert jobs or deliveries are delayed' TEST_QUEUE_FIXTURE=delayed
  run_case actual_query_failure 1 '1 alert jobs or deliveries failed in the last hour' TEST_QUEUE_FIXTURE=failed
else
  printf 'SKIP actual SQL cases (set TEST_HEALTH_DATABASE_URL to a disposable PostgreSQL database)\n'
fi
