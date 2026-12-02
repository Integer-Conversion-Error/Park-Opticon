#!/usr/bin/env bash
# Run from a trusted host with Docker access. Exit non-zero for monitoring.
set -uo pipefail

backend_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
compose_file="${COMPOSE_FILE:-$backend_dir/docker-compose.prod.yml}"
env_file="${ENV_FILE:-$backend_dir/.env.prod}"
health_url="${HEALTH_URL:-}"
max_queue_age="${MAX_QUEUE_AGE_SECONDS:-300}"
failures=()

if [[ ! "$max_queue_age" =~ ^[1-9][0-9]*$ ]]; then
  echo "MAX_QUEUE_AGE_SECONDS must be a positive integer" >&2
  exit 2
fi
if [[ ! "$health_url" =~ ^https://[^/]+/health$ ]]; then
  failures+=("HEALTH_URL must be an HTTPS /health URL")
elif ! curl --fail --silent --show-error --max-time 10 "$health_url" >/dev/null; then
  failures+=("public HTTPS health check failed")
fi

compose=(docker compose --env-file "$env_file" -f "$compose_file")
worker_id="$("${compose[@]}" ps -q alert-worker 2>/dev/null)"
if [[ -z "$worker_id" ]] || [[ "$(docker inspect --format '{{.State.Running}}' "$worker_id" 2>/dev/null)" != true ]]; then
  failures+=("alert worker is not running")
fi

# Check ready work and abandoned leases, not intentionally delayed retries.
# Failed deliveries in the past hour are surfaced so operators can investigate.
queue_state="$("${compose[@]}" exec -T postgres psql -U parkopticon -d parkopticon_db -At -F '|' -v ON_ERROR_STOP=1 -v max_age="$max_queue_age" <<'SQL'
SELECT
  (SELECT count(*) FROM alert_dispatch_jobs WHERE
    (status = 'pending' AND available_at < CURRENT_TIMESTAMP - make_interval(secs => :max_age)) OR
    (status = 'processing' AND (locked_at IS NULL OR locked_at < CURRENT_TIMESTAMP - make_interval(secs => :max_age)))) +
  (SELECT count(*) FROM notification_deliveries WHERE
    (status = 'pending' AND available_at < CURRENT_TIMESTAMP - make_interval(secs => :max_age)) OR
    (status = 'processing' AND (locked_at IS NULL OR locked_at < CURRENT_TIMESTAMP - make_interval(secs => :max_age)))),
  (SELECT count(*) FROM alert_dispatch_jobs WHERE status = 'failed' AND completed_at > CURRENT_TIMESTAMP - INTERVAL '1 hour') +
  (SELECT count(*) FROM notification_deliveries WHERE status = 'failed' AND failed_at > CURRENT_TIMESTAMP - INTERVAL '1 hour'
    AND COALESCE(error_message, '') NOT IN ('push device is inactive', 'push device owner changed'));
SQL
)" || queue_state=""
if [[ ! "$queue_state" =~ ^[0-9]+\|[0-9]+$ ]]; then
  failures+=("queue check failed")
else
  IFS='|' read -r delayed failed <<< "$queue_state"
  (( delayed == 0 )) || failures+=("$delayed alert jobs or deliveries are delayed")
  (( failed == 0 )) || failures+=("$failed alert jobs or deliveries failed in the last hour")
fi

if (( ${#failures[@]} )); then
  printf 'Park Opticon check failed: %s\n' "${failures[@]}" >&2
  # Optional executable receives each failure as an argument. It is responsible
  # for notifying the operator; the check itself contains no provider secrets.
  if [[ -n "${ALERT_HOOK:-}" ]]; then
    "$ALERT_HOOK" "${failures[@]}" || echo "Alert hook failed" >&2
  fi
  exit 1
fi
echo "Park Opticon HTTPS, worker, and queue checks passed"
