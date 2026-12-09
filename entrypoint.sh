#!/bin/sh
set -e

# Start the exporters and agent as children so they can all be stopped together.
/usr/local/bin/node_exporter \
  --web.listen-address=:9101 \
  --no-collector.cpu \
  --no-collector.meminfo \
  --no-collector.loadavg \
  --no-collector.diskstats \
  --no-collector.hwmon \
  --no-collector.thermal_zone \
  --no-collector.powersupplyclass \
  --no-collector.zfs \
  --no-collector.filesystem \
  --no-collector.uname &
exporter_pid=$!

/app/sim-daemon &
sim_pid=$!

/usr/local/bin/telemetry-agent run &
agent_pid=$!

cleanup() {
  trap - TERM INT
  kill "$agent_pid" "$sim_pid" "$exporter_pid" 2>/dev/null || true
  wait "$agent_pid" "$sim_pid" "$exporter_pid" 2>/dev/null || true
}

trap 'cleanup; exit 143' TERM
trap 'cleanup; exit 130' INT
status=0
wait "$agent_pid" || status=$?
cleanup
exit "$status"