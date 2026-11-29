#!/bin/bash
set -uo pipefail
umask 077
. "$(dirname "$0")/../lib.sh"
. "$RUN/digests.env"
record_deploy "$PROJECT" "$ENVN" web --version "$WEB_V1_DIGEST" --manifest-dir "$MAN" || exit 1

python3 - "$BIN" "$RUN" "$PROJECT" "$ENVN" "$AGENT_LISTEN" "$MAN" "$WEB_V1_DIGEST" "$(dirname "$0")/48-progress.py" <<'PY'
import contextlib
import http.client
import http.server
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import threading
import uuid
from urllib.parse import urlsplit

binary, run, project, environment, origin, manifest, digest, progress_driver = sys.argv[1:]
run = Path(run)
prefix = f'/v1/projects/{project}/environments/{environment}/'
token = os.environ['BERTHY_ADMIN_TOKEN']
request_id = f'{project}-{environment}-watch-{uuid.uuid4().hex}'
watchdog = 120
lock = threading.Lock()
admissions = attempts = 0
operation = events = cursor = None
resumed = []
forwarded = []
proxy_errors = []


class Proxy(http.server.BaseHTTPRequestHandler):
    # A separate HTTP/1.0 connection for every logical request prevents the
    # client's keep-alive transport from replaying a dropped status GET.
    def log_message(self, *args):
        pass

    def do_POST(self):
        global admissions
        if urlsplit(self.path).path == prefix + 'deploys':
            with lock:
                admissions += 1
        self.forward()

    def do_GET(self):
        global attempts
        path = urlsplit(self.path).path
        with lock:
            if cursor is not None and path == events:
                if attempts < 5:
                    return
                resumed.append(self.headers.get('Last-Event-ID'))
            if operation and path == prefix + f'operations/{operation}':
                attempts += 1
                if attempts <= 4:
                    return
                forwarded.append(attempts)
            initial_stream = path == events and cursor is None
        self.forward(initial_stream=initial_stream)

    def forward(self, initial_stream=False):
        global operation, events, cursor
        headers = {k: v for k, v in self.headers.items()
                   if k.lower() not in ('host', 'connection', 'accept-encoding')}
        length = int(self.headers.get('Content-Length', '0'))
        body = self.rfile.read(length) if length else None
        try:
            with contextlib.closing(http.client.HTTPConnection(origin, timeout=watchdog)) as conn:
                conn.request(self.command, self.path, body=body, headers=headers)
                response = conn.getresponse()
                is_stream = response.getheader('Content-Type', '').startswith('text/event-stream')
                if not is_stream:
                    data = response.read()
                    if response.status == 202 and body and json.loads(body).get('request_id') == request_id:
                        accepted = json.loads(data)
                        candidate = accepted['operation_id']
                        assert re.fullmatch('[0-9a-f]{32}', candidate), 'invalid admitted operation ID'
                        assert accepted['events_url'] == prefix + f'operations/{candidate}/events', 'unexpected events path'
                        with lock:
                            operation, events = candidate, accepted['events_url']
                    self.send_response(response.status)
                    self.send_header('Content-Length', str(len(data)))
                    self.end_headers()
                    self.wfile.write(data)
                    return
                self.send_response(response.status)
                self.send_header('Content-Type', 'text/event-stream')
                self.end_headers()
                frame_id = None
                for line in response:
                    if initial_stream and line.startswith(b'id: '):
                        frame_id = line[4:].strip().decode('ascii')
                    if initial_stream and line == b'\n' and frame_id:
                        # Arm the outage before the complete frame reaches the CLI.
                        with lock:
                            cursor = frame_id
                        self.wfile.write(line)
                        self.wfile.flush()
                        return
                    self.wfile.write(line)
        except (BrokenPipeError, ConnectionResetError):
            pass
        except Exception as error:
            with lock:
                proxy_errors.append(type(error).__name__)


def read_terminal(owned):
    path = prefix + f'operations/{owned}'
    with contextlib.closing(http.client.HTTPConnection(origin, timeout=watchdog)) as conn:
        conn.request('GET', path + '/events', headers={'Authorization': 'Bearer ' + token})
        response = conn.getresponse()
        assert response.status == 200 and b'\nevent: terminal\n' in response.read(), 'owned operation did not reach a terminal event'
        conn.request('GET', path, headers={'Authorization': 'Bearer ' + token})
        response = conn.getresponse()
        assert response.status == 200, 'could not read the terminal operation'
        return json.loads(response.read())


def run_watch():
    with http.server.ThreadingHTTPServer(('127.0.0.1', 0), Proxy) as server:
        server.daemon_threads = False
        config_path = run / 'operation watch proxy.json'
        config = json.loads((run / 'admin.json').read_text(encoding='utf-8'))
        config['projects'][project]['environments'][environment]['url'] = f'http://127.0.0.1:{server.server_port}'
        config_path.write_text(json.dumps(config), encoding='utf-8')
        proxy = threading.Thread(target=server.serve_forever)
        proxy.start()
        try:
            # Waiting on the child also reports the baseline's early exit,
            # when retry four can never arrive.
            return subprocess.run(
                [binary, 'deploy', 'web', '--version', digest, '--request-id', request_id,
                 '-e', environment, '--project', project, '--config', str(config_path),
                 '--manifest-dir', manifest, '--json'],
                stdin=subprocess.DEVNULL, capture_output=True, timeout=watchdog,
                env={**os.environ, 'NO_PROXY': '127.0.0.1'},
            )
        finally:
            server.shutdown()
            proxy.join()


def running_owned_operation():
    return subprocess.check_output(
        ['python3', progress_driver, '--owned-operation', str(run / 'state/state.db'), environment, request_id],
        text=True, timeout=watchdog,
    ).strip()


def drain_owned_operation():
    owned = operation or running_owned_operation()
    if not owned:
        return None
    try:
        return read_terminal(owned)
    except (AssertionError, OSError, http.client.HTTPException):
        if running_owned_operation() == owned:
            with contextlib.closing(http.client.HTTPConnection(origin, timeout=watchdog)) as conn:
                conn.request('POST', prefix + f'operations/{owned}/cancel', headers={'Authorization': 'Bearer ' + token})
                response = conn.getresponse()
                response.read()
                # The operation can cross its cancellation barrier while cleanup starts.
                assert response.status in (200, 409), f'cleanup cancellation returned HTTP {response.status}'
            read_terminal(owned)
        raise


def check_watch():
    try:
        child = run_watch()
    finally:
        terminal = drain_owned_operation()
    assert not proxy_errors, f'forwarding errors: {proxy_errors}'
    assert admissions == 1, f'expected one admission, saw {admissions}'
    assert cursor and forwarded and forwarded[0] == 5, (
        f'CLI exited {child.returncode} after {attempts} status reads; expected the fourth retry to reach the agent'
    )
    assert resumed and resumed[0] == cursor, f'expected the first resumed cursor to be {cursor}, saw {resumed}'
    assert terminal is not None, 'no terminal operation to compare'
    state = terminal['state']
    expected = {'succeeded': 0, 'failed': 1, 'rolled_back': 1, 'interrupted': 1, 'recovery_required': 1}
    assert state in expected and child.returncode == expected[state], (
        f'CLI exited {child.returncode} for recorded state {state}'
    )
    result = json.loads(child.stdout)
    assert (result['id'], result['state']) == (operation, state), 'CLI result differs from the recorded operation'
    assert b'incomplete event delivery' not in child.stderr, 'CLI reported incomplete delivery after resuming events'
    print(f'  PASS  one admission, four failed status GETs, cursor {cursor} resumed, state {state}', flush=True)


try:
    check_watch()
except AssertionError as error:
    print(f'  FAIL  operation watch: {error}', flush=True)
    sys.exit(1)
except Exception as error:
    print(f'  FAIL  operation watch: fixture error ({type(error).__name__})', flush=True)
    sys.exit(1)
PY
