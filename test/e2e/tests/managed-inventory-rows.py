#!/usr/bin/env python3
"""Check scenario 83's snapshot assertion against ambiguous fixture rows."""
from pathlib import Path
import re
import subprocess
import sys
import tempfile

scenario = (Path(__file__).resolve().parents[1] / "scenarios/83-managed-inventory.sh").read_text(encoding="utf-8")
match = re.search(r"if python3 - \"\$LOG/tui-inventory/out/\$file.txt\" \"\$name\"(?: \"\$kind\")? <<'PY'\n(.*?)\nPY", scenario, re.S)
if not match:
    raise SystemExit("scenario row checker not found")
checker = match.group(1)
with tempfile.TemporaryDirectory() as directory:
    screen = Path(directory) / "screen.txt"
    def accepts(text, kind, name):
        screen.write_text(text, encoding="utf-8")
        return subprocess.run([sys.executable, "-c", checker, str(screen), name, kind], check=False).returncode == 0
    compose = "│ ▌  demo-prod-foreign…   compose   foreign   demo-prod-foreigncompose   1/1 │\n"
    service = "│ ▌  demo-prod-foreign   swarm   foreign   demo-prod-foreign   1/1 │\n"
    if accepts(compose, "swarm", "demo-prod-foreign"):
        raise SystemExit("Compose row was accepted as the similarly named Swarm service")
    if accepts(service, "compose", "demo-prod-foreign"):
        raise SystemExit("Swarm row was accepted as a Compose project")
    if accepts(service.replace("demo-prod-foreign   1/1", "demo-prod-foreig…   1/1"), "swarm", "demo-prod-foreign"):
        raise SystemExit("truncated Docker name was accepted")
    if not accepts(service, "swarm", "demo-prod-foreign"):
        raise SystemExit("matching Swarm row was rejected")
    if not accepts(compose, "compose", "demo-prod-foreigncompose"):
        raise SystemExit("matching Compose row was rejected")
print("Scenario 83 row identity checks passed.")
