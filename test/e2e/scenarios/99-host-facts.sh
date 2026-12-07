#!/bin/bash
# Check that the agent's host facts reach stats and the Server tab.
set -uo pipefail
. "$(dirname "$0")/../lib.sh"

if ! cpu_count=$(grep -c '^cpu[0-9]' /proc/stat); then
  fail 'read CPU count from /proc/stat' 'no per-CPU lines'
  finish
fi
initial_sample() {
  stats_json=$(adm stats --json 2>&1) &&
    jq -e '.host | type == "object"' <<<"$stats_json" >/dev/null
}
if ! wait_for 'initial host sample' initial_sample; then
  fail 'read stats' "$stats_json"
  finish
fi
pass 'read stats'
if ! read -r now _ < /proc/uptime; then
  fail 'read /proc/uptime' 'could not read host uptime after stats'
  finish
fi
expect_eq 'stats CPU count matches /proc/stat' "$cpu_count" "$(jq -r '.host.cpu_count | numbers' <<<"$stats_json")"

if jq -e '.host | type == "object" and
    ((has("cpu_temp_celsius") | not) or (.cpu_temp_celsius | type == "number" and . >= 1 and . <= 150))' <<<"$stats_json" >/dev/null; then
  pass 'stats temperature is absent or between 1 and 150 Celsius'
else
  fail 'stats temperature is absent or between 1 and 150 Celsius' "$(jq -c '.host.cpu_temp_celsius' <<<"$stats_json")"
fi
has_temperature=$(jq -r '.host | has("cpu_temp_celsius")' <<<"$stats_json")

newer_sample() {
  local sample
  sample=$(adm stats --json) || return 1
  newer_json=$(jq -ce --arg first "$first_time" 'select((.time | type == "string") and .time != $first)' <<<"$sample")
}

if first_uptime=$(jq -er --argjson now "${now%%.*}" '.host.uptime_seconds | numbers | select(. > 0 and . <= $now and . == floor)' <<<"$stats_json"); then
  pass 'stats uptime is a positive whole second no later than /proc/uptime'
  newer_json=
  if first_time=$(jq -er '.time | strings | select(length > 0)' <<<"$stats_json"); then
    for i in $(seq 1 180); do newer_sample && break; sleep 1; done
  fi
  if [ -z "$newer_json" ]; then
    fail 'uptime advances in a newer sample' "first uptime $first_uptime; no newer sample arrived"
  elif jq -e --argjson first "$first_uptime" '.host.uptime_seconds | numbers | . > $first and . == floor' <<<"$newer_json" >/dev/null; then
    pass 'uptime advances in a newer sample'
  else
    fail 'uptime advances in a newer sample' "first uptime $first_uptime; next uptime $(jq -r '.host.uptime_seconds' <<<"$newer_json")"
  fi
else
  fail 'stats uptime is a positive whole second no later than /proc/uptime' "stats uptime $(jq -r '.host.uptime_seconds' <<<"$stats_json"); /proc/uptime $now"
fi

out=$(drive host-facts "\"$BIN\" ui -e \"$ENVN\" --project \"$PROJECT\" --config \"$RUN/admin.json\"" <<'JSON'
[
  {"wait_text":"Apps ·","timeout":"20s"},
  {"keys":["3"]},
  {"wait_text":"Uptime","timeout":"20s"},
  {"snapshot":"server"},
  {"keys":["q"]},
  {"expect_exit":0}
]
JSON
); code=$?
expect_code 'Server tab opens and shows Uptime' 0 "$code" "$out"
[ "$code" -eq 0 ] || finish

host=$(awk '
  /^╭─ Host / { host = 1 }
  host {
    sub(/││.*/, "│")
    sub(/╮╭.*/, "╮")
    sub(/╯╰.*/, "╯")
    print
    if (/^╰/) exit
  }
' "$LOG/tui-host-facts/out/server.txt")
core_unit=cores
[ "$cpu_count" -ne 1 ] || core_unit=core
if grep -Eq "^│ Load .* · $cpu_count $core_unit[[:space:]]*│$" <<<"$host"; then
  pass 'Server Load line ends with the host CPU count'
else
  fail 'Server Load line ends with the host CPU count' "expected · $cpu_count $core_unit"
fi
if grep -Eq '^│ Uptime +[0-9]+[smhd][[:space:]]*│$' <<<"$host"; then
  pass 'Server Uptime line shows a whole age'
else
  fail 'Server Uptime line shows a whole age' 'expected seconds, minutes, hours or days'
fi
if [ "$has_temperature" = true ]; then
  expect_contains 'Server CPU line shows the reported temperature' "$(grep '^│ CPU ' <<<"$host")" '°C'
else
  expect_not_contains 'Server Host pane leaves out absent temperature' "$host" '°C'
fi
finish
