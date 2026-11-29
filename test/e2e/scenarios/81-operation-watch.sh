#!/bin/bash
set -uo pipefail
umask 077
. "$(dirname "$0")/../lib.sh"
. "$RUN/digests.env"
record_deploy "$PROJECT" "$ENVN" web --version "$WEB_V1_DIGEST" --manifest-dir "$MAN" || exit 1

python3 - "$BIN" "$MCP_BIN" "$RUN" "$PROJECT" "$ENVN" "$AGENT_LISTEN" "$MAN" "$WEB_V1_DIGEST" "$(dirname "$0")/48-progress.py" <<'PY'
import contextlib
import http.client
import http.server
import json
import os
from pathlib import Path
import re
import shlex
import signal
import subprocess
import sys
import threading
import uuid
from urllib.parse import urlsplit

binary, mcp_driver, run, project, environment, origin, manifest, digest, progress_driver = sys.argv[1:]
run = Path(run)
prefix = f'/v1/projects/{project}/environments/{environment}/'
token = os.environ['BERTHY_ADMIN_TOKEN']
watchdog = 120


class Watch:
    def __init__(self, mode):
        self.mode = mode
        self.config = run / f'operation watch {mode}.json'
        self.admission = prefix + ('deploys' if mode == 'cli' else 'restart')
        self.request_id = f'{project}-{environment}-watch-{uuid.uuid4().hex}' if mode == 'cli' else None
        self.lock = threading.Lock()
        self.admissions = self.attempts = self.dropped = 0
        self.follow_reads = 0
        self.operation = self.events = self.cursor = None
        self.resumed = []
        self.forwarded = []
        self.proxy_errors = []


class Proxy(http.server.BaseHTTPRequestHandler):
    # A separate HTTP/1.0 connection for every logical request prevents the
    # client's keep-alive transport from replaying a dropped status GET.
    def log_message(self, *args):
        pass

    def do_POST(self):
        self.forward(admission=urlsplit(self.path).path == self.server.watch.admission)

    def do_GET(self):
        watch = self.server.watch
        path = urlsplit(self.path).path
        refused = False
        with watch.lock:
            if watch.cursor is not None and path == watch.events:
                if watch.attempts < 5:
                    return
                watch.resumed.append(self.headers.get('Last-Event-ID'))
            if watch.mode == 'mcp-invalid-events' and watch.operation:
                watch.follow_reads += 1
            elif watch.operation and path == prefix + f'operations/{watch.operation}':
                watch.attempts += 1
                if watch.mode == 'mcp-refused':
                    refused = True
                elif watch.attempts <= 4:
                    watch.dropped += 1
                    return
                else:
                    watch.forwarded.append(watch.attempts)
            initial_stream = watch.mode == 'cli' and path == watch.events and watch.cursor is None
        if refused:
            data = b'{"message":"watch fixture refused status"}'
            self.send_response(403)
            self.send_header('Content-Length', str(len(data)))
            self.end_headers()
            self.wfile.write(data)
            return
        self.forward(initial_stream=initial_stream)

    def forward(self, initial_stream=False, admission=False):
        watch = self.server.watch
        headers = {k: v for k, v in self.headers.items()
                   if k.lower() not in ('host', 'connection', 'accept-encoding')}
        length = int(self.headers.get('Content-Length', '0'))
        body = self.rfile.read(length) if length else None
        try:
            if admission:
                with watch.lock:
                    watch.admissions += 1
                    assert watch.admissions == 1, 'operation was submitted more than once'
                    request_id = json.loads(body)['request_id']
                    if watch.mode == 'cli':
                        assert request_id == watch.request_id, 'unexpected CLI request ID'
                    else:
                        assert re.fullmatch('[0-9a-f]{32}', request_id), 'invalid MCP request ID'
                        watch.request_id = request_id
            with contextlib.closing(http.client.HTTPConnection(origin, timeout=watchdog)) as conn:
                conn.request(self.command, self.path, body=body, headers=headers)
                response = conn.getresponse()
                is_stream = response.getheader('Content-Type', '').startswith('text/event-stream')
                if not is_stream:
                    data = response.read()
                    if admission and response.status == 202:
                        accepted = json.loads(data)
                        candidate = accepted['operation_id']
                        assert re.fullmatch('[0-9a-f]{32}', candidate), 'invalid admitted operation ID'
                        assert accepted['events_url'] == prefix + f'operations/{candidate}/events', 'unexpected events path'
                        # Retain the genuine operation for direct teardown even if the client refuses the response.
                        with watch.lock:
                            watch.operation, watch.events = candidate, accepted['events_url']
                        if watch.mode == 'mcp-invalid-events':
                            accepted['events_url'] += '?unexpected=1'
                            data = json.dumps(accepted).encode('utf-8')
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
                        with watch.lock:
                            watch.cursor = frame_id
                        self.wfile.write(line)
                        self.wfile.flush()
                        return
                    self.wfile.write(line)
        except (BrokenPipeError, ConnectionResetError):
            pass
        except Exception as error:
            with watch.lock:
                watch.proxy_errors.append(type(error).__name__)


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


@contextlib.contextmanager
def loopback_proxy(watch, handler):
    with http.server.ThreadingHTTPServer(('127.0.0.1', 0), handler) as server:
        server.daemon_threads = False
        server.watch = watch
        fixture_config = 'ci.json' if watch.mode.startswith('mcp-') else 'admin.json'
        config = json.loads((run / fixture_config).read_text(encoding='utf-8'))
        config['projects'][project]['environments'][environment]['url'] = f'http://127.0.0.1:{server.server_port}'
        watch.config.write_text(json.dumps(config), encoding='utf-8')
        proxy = threading.Thread(target=server.serve_forever)
        proxy.start()
        try:
            yield
        finally:
            server.shutdown()
            proxy.join()


def run_watch(watch):
    with loopback_proxy(watch, Proxy):
        scope = ['-e', environment, '--project', project, '--config', str(watch.config), '--manifest-dir', manifest]
        if watch.mode == 'cli':
            args = [binary, 'deploy', 'web', '--version', digest, '--request-id', watch.request_id, '--json', *scope]
        else:
            script = run / f'{watch.mode}-calls.json'
            script.write_text(json.dumps([{'tool': 'execute_resource_command',
                                           'args': {'command': 'restart', 'resource_name': 'web'}}]), encoding='utf-8')
            args = [mcp_driver, '--command', ' '.join(map(shlex.quote, [binary, 'mcp', *scope])),
                    '--script', str(script), '--out', str(run / f'{watch.mode}-results.json'), '--timeout', '90s']
        # Waiting on the child also reports the baseline's early exit,
        # when retry four can never arrive.
        return subprocess.run(
            args,
            stdin=subprocess.DEVNULL, capture_output=True, timeout=watchdog,
            env={**os.environ, 'NO_PROXY': '127.0.0.1'},
        )


def running_owned_operation(watch):
    if not watch.request_id:
        return ''
    return subprocess.check_output(
        ['python3', progress_driver, '--owned-operation', str(run / 'state/state.db'), environment, watch.request_id],
        text=True, timeout=watchdog,
    ).strip()


def drain_owned_operation(watch):
    owned = watch.operation or running_owned_operation(watch)
    if not owned:
        return None
    try:
        return read_terminal(owned)
    except (AssertionError, OSError, http.client.HTTPException):
        if running_owned_operation(watch) == owned:
            with contextlib.closing(http.client.HTTPConnection(origin, timeout=watchdog)) as conn:
                conn.request('POST', prefix + f'operations/{owned}/cancel', headers={'Authorization': 'Bearer ' + token})
                response = conn.getresponse()
                response.read()
                # The operation can cross its cancellation barrier while cleanup starts.
                assert response.status in (200, 409), f'cleanup cancellation returned HTTP {response.status}'
            read_terminal(owned)
        raise


def run_case(watch):
    try:
        child = run_watch(watch)
    finally:
        terminal = drain_owned_operation(watch)
    assert not watch.proxy_errors, f'forwarding errors: {watch.proxy_errors}'
    assert watch.admissions == 1, f'expected one admission, saw {watch.admissions}'
    assert terminal is not None, 'no terminal operation to compare'
    return child, terminal


def check_retries(watch):
    assert watch.dropped == 4 and watch.forwarded and watch.forwarded[0] == 5, (
        f'{watch.mode} dropped {watch.dropped} of {watch.attempts} status reads; expected the fourth retry to reach the agent'
    )


def check_cli_watch():
    watch = Watch('cli')
    child, terminal = run_case(watch)
    check_retries(watch)
    assert watch.cursor and watch.resumed and watch.resumed[0] == watch.cursor, (
        f'expected the first resumed cursor to be {watch.cursor}, saw {watch.resumed}'
    )
    state = terminal['state']
    expected = {'succeeded': 0, 'failed': 1, 'rolled_back': 1, 'interrupted': 1, 'recovery_required': 1}
    assert state in expected and child.returncode == expected[state], (
        f'CLI exited {child.returncode} for recorded state {state}'
    )
    result = json.loads(child.stdout)
    assert (result['id'], result['state']) == (watch.operation, state), 'CLI result differs from the recorded operation'
    assert b'incomplete event delivery' not in child.stderr, 'CLI reported incomplete delivery after resuming events'
    print(f'  PASS  CLI: one admission, four failed status GETs, cursor {watch.cursor} resumed, state {state}', flush=True)


def check_mcp_watch(mode):
    watch = Watch(mode)
    child, terminal = run_case(watch)
    assert child.returncode == 0, f'MCP driver exited {child.returncode}'
    with (run / f'{mode}-results.json').open(encoding='utf-8') as output:
        answer, = json.load(output)['calls']
    if mode == 'mcp-recovered':
        check_retries(watch)
        result = answer.get('structured') or {}
        assert result.get('operation_id') == terminal['id'] and result.get('state') == terminal['state'], (
            'MCP result differs from the recorded operation'
        )
        assert result.get('reason', '') == (terminal.get('reason') or terminal.get('error', '')), 'MCP reason differs'
        assert answer['is_error'] == (terminal['state'] != 'succeeded'), 'MCP is_error differs from the recorded state'
        print(f"  PASS  MCP: one admission, four failed status GETs, state {terminal['state']}", flush=True)
    elif mode == 'mcp-refused':
        assert watch.attempts == 1 and not watch.forwarded, f'MCP made {watch.attempts} status reads after refusal'
        assert answer['is_error'] and answer.get('structured') == {'operation_id': watch.operation, 'state': 'unknown'}, (
            'MCP refused status did not produce a structured unknown outcome'
        )
        config_arg = "'" + str(watch.config).replace("'", r"'\''") + "'"
        scope = f"{watch.operation} -e {environment} --project {project} --config {config_arg}"
        expected = ('agent returned HTTP 403: watch fixture refused status',
                    f'watch lost; operation {watch.operation} may continue',
                    f'inspect: berthy diagnostics {scope}', f'cancel: berthy cancel {scope}')
        assert all(line in answer['text'].splitlines() for line in expected), 'MCP refusal lacked scoped recovery guidance'
        print('  PASS  MCP: one refused status GET, unknown outcome with recovery commands', flush=True)
    else:
        assert watch.follow_reads == 0, f'MCP made {watch.follow_reads} follow-up GETs after an invalid events URL'
        assert answer['is_error'] and answer['text'] == 'invalid agent response', 'MCP did not reject the admission URL'
        print('  PASS  MCP: one restart admitted, invalid events URL refused before any follow-up read', flush=True)


def check_ps_interrupt(as_json):
    arrived, release = threading.Event(), threading.Event()

    class PSProxy(Proxy):
        def do_GET(self):
            if self.path != prefix + 'apps':
                self.send_error(404)
                return
            arrived.set()
            release.wait()

    watch = Watch('ps')
    with loopback_proxy(watch, PSProxy):
        args = [binary, 'ps', '-e', environment, '--project', project, '--config', str(watch.config)]
        if as_json:
            args.append('--json')
        with subprocess.Popen(args, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE) as child:
            try:
                assert arrived.wait(watchdog), 'ps did not request apps'
                child.send_signal(signal.SIGINT)
                stdout, stderr = child.communicate(timeout=watchdog)
            finally:
                release.set()
                if child.poll() is None:
                    child.kill()
                child.wait()
    mode = 'JSON' if as_json else 'text'
    assert child.returncode == 130, f'ps ({mode}) exited {child.returncode} on SIGINT'
    assert not stdout and not stderr, f'ps ({mode}) printed output after SIGINT'
    print(f'  PASS  ps ({mode}): SIGINT exits 130 with no diagnostic', flush=True)


try:
    check_cli_watch()
    check_mcp_watch('mcp-recovered')
    check_mcp_watch('mcp-refused')
    check_mcp_watch('mcp-invalid-events')
    for as_json in (False, True):
        check_ps_interrupt(as_json)
except AssertionError as error:
    print(f'  FAIL  operation watch: {error}', flush=True)
    sys.exit(1)
except Exception as error:
    print(f'  FAIL  operation watch: fixture error ({type(error).__name__})', flush=True)
    sys.exit(1)
PY
