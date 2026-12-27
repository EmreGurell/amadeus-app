"""Run the launcher against fake executables; no real services or Keychain."""
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

LAUNCHER = Path(__file__).with_name('amadeus-gateway-launcher.zsh')


class GatewayLauncherTests(unittest.TestCase):
    def run_launcher(self, centre=False, delayed=False):
        with tempfile.TemporaryDirectory(prefix='amadeus-launcher-test-') as tmp:
            root = Path(tmp)
            security = root / 'security'
            curl = root / 'curl'
            gateway = root / 'gateway'
            result = root / 'result.json'
            probe = root / 'probe'
            counter = root / 'counter'
            security.write_text('''#!/bin/zsh
if [[ "$*" == *local.amadeus.gateway.backend* ]]; then
  count=0
  [[ ! -f "$TEST_COUNTER" ]] || count=$(cat "$TEST_COUNTER")
  count=$((count + 1))
  print -r -- "$count" > "$TEST_COUNTER"
  if [[ "$TEST_DELAYED" == 1 && "$count" -lt 3 ]]; then exit 44; fi
  print -r -- device-fixture
else
  print -r -- gateway-fixture
fi
''')
            curl.write_text('''#!/bin/zsh
print -r -- "${@[-1]}" > "$TEST_PROBE"
''')
            # Verify credentials inside the fake process without logging them.
            gateway.write_text('''#!/bin/zsh
[[ "$AMADEUS_GATEWAY_TOKEN" == gateway-fixture ]] || exit 70
if [[ -n "${AMADEUS_CENTER_URL:-}" ]]; then
  [[ "$AMADEUS_TASKS_TOKEN" == centre-fixture ]] || exit 71
else
  [[ "$AMADEUS_TASKS_TOKEN" == device-fixture ]] || exit 72
fi
typeset -a args
args=("$@")
[[ " ${args[*]} " == *" -tasks-source "* ]] || exit 73
[[ " ${args[*]} " == *" -tasks-source ${TEST_BACKEND_URL} "* ]] || exit 74
[[ " ${args[*]} " == *" -tasks-runner-kind desktop "* ]] || exit 75
# H5.2e: what the NEXT start runs outside the cage is named through the
# environment (an older gateway binary ignores it, a flag would stop it).
[[ "$AMADEUS_BASH_SANDBOX_PROTECT" == "${TEST_ROOT}/deploy/local:${TEST_ROOT}/apps/dashboard/backend/dist:${TEST_ROOT}/.secrets" ]] || exit 76
[[ "${args[*]}" != *bash-sandbox* ]] || exit 77
print -r -- '{"authenticated":true}' > "$TEST_RESULT"
''')
            for executable in [security, curl, gateway]:
                executable.chmod(0o700)
            script = LAUNCHER.read_text()
            replacements = {
                'PROJECT_DIR': str(root),
                'GATEWAY_BIN': str(gateway),
                'LOG_DIR': str(root / 'logs'),
            }
            lines = script.splitlines()
            for index, line in enumerate(lines):
                for key, value in replacements.items():
                    if line.startswith(f'readonly {key}='):
                        lines[index] = f'readonly {key}="{value}"'
            script = '\n'.join(lines).replace('/usr/bin/security', str(security)).replace('/usr/bin/curl', str(curl))
            test_launcher = root / 'launcher.zsh'
            test_launcher.write_text(script)
            env = {k: v for k, v in os.environ.items() if not k.startswith('AMADEUS_')}
            env.update(TEST_ROOT=str(root), TEST_COUNTER=str(counter), TEST_DELAYED='1' if delayed else '0', TEST_RESULT=str(result), TEST_PROBE=str(probe), TEST_BACKEND_URL='https://centre.example' if centre else 'http://127.0.0.1:3100')
            if centre:
                env.update(AMADEUS_CENTER_URL='https://centre.example', AMADEUS_CENTER_TOKEN='centre-fixture')
            process = subprocess.run(['/bin/zsh', str(test_launcher)], env=env, capture_output=True, timeout=5)
            self.assertEqual(process.returncode, 0, 'launcher failed against fake executables')
            self.assertEqual(process.stdout, b'')
            self.assertEqual(process.stderr, b'')
            self.assertEqual(json.loads(result.read_text()), {'authenticated': True})
            self.assertEqual(probe.read_text().strip(), ('https://centre.example' if centre else 'http://127.0.0.1:3100') + '/auth/status')
            if delayed:
                self.assertGreaterEqual(int(counter.read_text()), 3)
            if centre:
                self.assertFalse(counter.exists(), 'centre mode must use its own credential')

    def test_local_gateway_gets_keychain_device_credential(self):
        self.run_launcher()

    def test_first_run_waits_for_desktop_to_provision_credential(self):
        self.run_launcher(delayed=True)

    def test_centre_gateway_keeps_its_existing_credential(self):
        self.run_launcher(centre=True)


if __name__ == '__main__':
    unittest.main()
