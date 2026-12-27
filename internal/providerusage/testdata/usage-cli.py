#!/usr/bin/env python3
import json, os, sys, time, subprocess
from pathlib import Path
brand = 'codex' if sys.argv[1:] == ['app-server'] else 'claude'
if brand == 'claude':
    assert sys.argv[1:] == ['-p', '--input-format', 'stream-json', '--output-format', 'stream-json', '--verbose', '--setting-sources', '', '--tools', '']
home = Path(os.environ['CODEX_HOME' if brand == 'codex' else 'CLAUDE_CONFIG_DIR'])
mode = (home / 'mode').read_text() if (home / 'mode').exists() else 'ok'
def emit(value):
    print(json.dumps(value), flush=True)
for line in sys.stdin:
    req = json.loads(line)
    if brand == 'claude':
        assert req['type'] == 'control_request'
        subtype = req['request']['subtype']
        assert subtype in ['initialize', 'get_usage']
        reply = {'type': 'control_response', 'response': {'subtype': 'success', 'request_id': req['request_id'], 'response': {}}}
        target = subtype == 'get_usage'
    else:
        method = req['method']
        assert method in ['initialize', 'initialized', 'account/rateLimits/read']
        if method == 'initialized':
            continue
        reply = {'jsonrpc': '2.0', 'id': req['id'], 'result': {}}
        target = method == 'account/rateLimits/read'
    if target:
        if mode.startswith('child-'):
            subprocess.Popen([sys.executable, '-c', "import sys,time;from pathlib import Path;time.sleep(0.4);Path(sys.argv[1]).write_text('alive')", str(home / 'survived')])
            (home / 'child-started').write_text('started')
        if mode == 'child-timeout':
            time.sleep(10)
        if mode == 'timeout':
            time.sleep(10)
        if mode == 'stderr-auth':
            print('Not logged in', file=sys.stderr)
            sys.exit(1)
        if mode == 'exit':
            print('synthetic-private-diagnostic', file=sys.stderr)
            sys.exit(1)
        data = {'unknown_future_key': {'anything': True}}
        if brand == 'claude':
            data.update(rate_limits_available=mode != 'unsupported', subscription_type='test', rate_limits={'five_hour': {'utilization': 23, 'resets_at': '2026-10-20T01:00:00Z'}, 'seven_day': {'utilization': 60}, 'seven_day_opus': {'utilization': 7}, 'seven_day_sonnet': None, 'future_model': None, 'limits': [{'kind': 'weekly_scoped'}], 'model_scoped': [], 'member_dashboard_available': False})
            reply['response']['response'] = data
            if mode in ['error', 'auth']:
                reply['response'] = {'subtype': 'error', 'request_id': req['request_id'], 'error': 'Not logged in' if mode == 'auth' else 'synthetic-private-diagnostic'}
            if mode == 'unknown':
                reply['response']['subtype'] = 'future'
            if mode == 'missing':
                del reply['response']['subtype']
        else:
            data.update(rateLimits={'primary': {'usedPercent': 12, 'windowDurationMins': 300, 'resetsAt': 1792458000}, 'secondary': {'usedPercent': 91, 'windowDurationMins': 10080}, 'credits': {'unlimited': False}, 'future': None})
            reply['result'] = data
            if mode in ['error', 'auth']:
                reply = {'id': req['id'], 'error': {'code': -32000, 'message': 'Not logged in' if mode == 'auth' else 'synthetic-private-diagnostic'}}
            if mode == 'unknown':
                reply['result'] = {'future': True}
        emit({'type': 'ignored', 'method': 'notification'})
    emit(reply)
