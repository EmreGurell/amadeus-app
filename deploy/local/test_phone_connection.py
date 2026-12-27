"""Run phone-connection.sh and the backend launcher against fakes; no real Tailscale, Keychain or backend."""
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

HERE = Path(__file__).parent
FAKE = r"""#!/bin/bash
S="$FAKE_DIR/serve.json"
echo "$*" >> "$FAKE_DIR/calls"
case "$*" in
  "status --json") cat "$FAKE_DIR/status.json" ;;
  "serve status --json") cat "$S" 2>/dev/null || echo '{}' ;;
  "serve --bg --https=443 http://127.0.0.1:3100")
    echo '{"TCP":{"443":{"HTTPS":true}},"Web":{"mac.tail1.ts.net:443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:3100"}}}}}' > "$S" ;;
  "serve --https=443 off") rm -f "$S" ;;
  *) echo "beklenmeyen: $*" >&2; exit 99 ;;
esac
"""


class PhoneConnectionTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="amadeus-phone-test-")
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        (self.root / "ts").write_text(FAKE)
        (self.root / "ts").chmod(0o700)
        self.status("Running")
        self.host = self.root / ".amadeus" / "phone-host"

    def status(self, state):
        (self.root / "status.json").write_text(json.dumps({"BackendState": state, "Self": {"DNSName": "Mac.tail1.ts.net."}}))

    def run_script(self, *args):
        env = {"HOME": str(self.root), "PATH": "/usr/bin:/bin", "FAKE_DIR": str(self.root), "TAILSCALE_APP": str(self.root / "ts")}
        return subprocess.run(["/bin/bash", str(HERE / "phone-connection.sh"), *args], env=env, capture_output=True, text=True, timeout=30)

    def test_on_twice_then_off(self):
        for _ in range(2):
            done = self.run_script("on")
            self.assertEqual(done.returncode, 0, done.stderr)
            self.assertEqual(self.host.read_text(), "mac.tail1.ts.net\n")
        self.assertEqual((self.root / "calls").read_text().count("--bg"), 1)
        self.assertEqual(self.run_script("off").returncode, 0)
        self.assertFalse(self.host.exists())
        self.assertFalse((self.root / "serve.json").exists())

    def test_leaves_what_it_did_not_make(self):
        other = {"TCP": {"443": {"HTTPS": True}}, "Web": {"mac.tail1.ts.net:443": {"Handlers": {"/": {"Proxy": "http://127.0.0.1:9"}}}}}
        ours = {"TCP": {"443": {"HTTPS": True}}, "Web": {"mac.tail1.ts.net:443": {"Handlers": {"/": {"Proxy": "http://127.0.0.1:3100"}}}}, "AllowFunnel": {"mac.tail1.ts.net:443": True}}
        for config, code in ((other, 4), (ours, 5)):
            (self.root / "serve.json").write_text(json.dumps(config))
            self.assertEqual(self.run_script("on").returncode, code)
            self.assertFalse(self.host.exists())
            self.assertEqual(self.run_script("off").returncode, 5 if code == 5 else 0)
            self.assertEqual(json.loads((self.root / "serve.json").read_text()), config)

    def test_not_signed_in_or_not_installed(self):
        self.status("NeedsLogin")
        self.assertEqual(self.run_script("on").returncode, 3)
        (self.root / "ts").unlink()
        self.assertEqual(self.run_script("on").returncode, 2)
        self.assertFalse(self.host.exists())

    def test_the_launcher_passes_only_a_tailscale_name(self):
        script = (HERE / "amadeus-backend-launcher.zsh").read_text()
        part = script[script.index("unset AMADEUS_PHONE_HOST"):script.index('mkdir -p "$LOG_DIR"')]
        self.host.parent.mkdir()
        for text, want in ((None, ""), ("mac.tail1.ts.net\n", "mac.tail1.ts.net"), ("evil.example\n", ""), ("a.ts.net.evil.example\n", ""), ("$(id).ts.net\n", "")):
            if text is not None:
                self.host.write_text(text)
            done = subprocess.run(["/bin/zsh", "-euc", part + '\nprint -r -- "${AMADEUS_PHONE_HOST:-}"'],
                                  env={"HOME": str(self.root), "PATH": "/usr/bin:/bin", "AMADEUS_PHONE_HOST": "eski.ts.net"}, capture_output=True, text=True, timeout=30)
            self.assertEqual(done.stdout.strip(), want, done.stderr)


if __name__ == "__main__":
    unittest.main()
