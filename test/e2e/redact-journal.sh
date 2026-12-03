#!/bin/bash
# Consume escapes inside a URL while leaving escaped closing quotes intact.
sed -E 's~(https?://([^[:space:]?"<>\\]|\\[^[:space:]"<>])*)\?([^[:space:]"<>\\]|\\[^[:space:]"<>])*~\1?REDACTED~gI'
