#!/bin/bash
sed -E 's|(https?://[^[:space:]?"<>\\]*)\?[^[:space:]"<>\\]*|\1?REDACTED|gI'
