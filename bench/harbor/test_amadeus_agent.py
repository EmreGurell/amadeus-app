"""Adapter tests that need neither Docker nor an API key.

    PYTHONPATH=bench/harbor ~/.local/share/uv/tools/harbor/bin/python \
        -m unittest discover -s bench/harbor -p 'test_*.py' -v
"""

from __future__ import annotations

import asyncio
import json
import shlex
import tempfile
import unittest
from dataclasses import dataclass, field
from pathlib import Path
from unittest import mock

import yaml

import amadeus_agent
from amadeus_agent import AmadeusAgent
from harbor.environments.base import ExecResult
from harbor.models.agent.context import AgentContext

FAKE_KEY = "sk-ant-test-0123456789"
MODEL = "anthropic/claude-sonnet-5-5"
OPENAI_MODEL = "openai/gpt-6-luna"
FAKE_ACCESS_TOKEN = "access-token-test-sentinel"
FAKE_REFRESH_TOKEN = "refresh-token-test-sentinel"
CODEX_AUTH_PATH = "/tmp/amadeus-home/codex-bench/auth.json"


@dataclass
class FakeEnv:
    """Records what the adapter does to a container instead of doing it."""

    machine: str = "x86_64"
    ca_present: bool = True
    default_user: str | int | None = None
    execs: list[dict] = field(default_factory=list)
    uploads: list[tuple[Path, str]] = field(default_factory=list)
    upload_contents: dict[str, bytes] = field(default_factory=dict)

    async def exec(self, command, cwd=None, env=None, timeout_sec=None, user=None):
        self.execs.append({"command": command, "env": env, "user": user, "cwd": cwd})
        if command == "uname -m":
            return ExecResult(stdout=self.machine + "\n", stderr="", return_code=0)
        if command.startswith("test -s /etc/ssl/certs/ca-certificates.crt"):
            return ExecResult(stdout="", stderr="", return_code=0 if self.ca_present else 2)
        return ExecResult(stdout="", stderr="", return_code=0)

    async def upload_file(self, source_path, target_path):
        self.uploads.append((Path(source_path), target_path))
        # The adapter uploads from a temp dir that is gone by assert time.
        source = Path(source_path)
        if source.is_file() and source.stat().st_size < 4096:
            self.upload_contents[target_path] = source.read_bytes()


def make_agent(
    tmp: Path,
    *,
    key: str | None = FAKE_KEY,
    model: str | None = MODEL,
    env: dict[str, str] | None = None,
    **kw,
):
    logs = tmp / "logs"
    logs.mkdir(exist_ok=True)
    extra_env = {"ANTHROPIC_API_KEY": key} if key else {}
    extra_env.update(env or {})
    return AmadeusAgent(logs_dir=logs, model_name=model, extra_env=extra_env, **kw)


def make_binaries(tmp: Path) -> Path:
    dist = tmp / "dist"
    dist.mkdir()
    for arch in ("amd64", "arm64"):
        (dist / f"amadeus-linux-{arch}").write_bytes(f"fake-{arch}".encode())
    return dist


class AmadeusAgentTest(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.tmp = Path(self._tmp.name)
        self.addCleanup(self._tmp.cleanup)

    # -- identity ---------------------------------------------------------

    def test_name(self):
        self.assertEqual(AmadeusAgent.name(), "amadeus")

    def test_import_path_resolves(self):
        # Harbor imports the class from "module:Class"; make sure ours is one.
        self.assertEqual(AmadeusAgent.import_path(), "amadeus_agent:AmadeusAgent")

    # -- install ----------------------------------------------------------

    def test_install_picks_the_binary_by_container_architecture(self):
        for machine, arch in [("x86_64", "amd64"), ("aarch64", "arm64"), ("arm64", "arm64")]:
            with self.subTest(machine=machine):
                tmp = Path(tempfile.mkdtemp(dir=self.tmp))
                agent = make_agent(tmp, binary_dir=make_binaries(tmp))
                env = FakeEnv(machine=machine)

                asyncio.run(agent.install(env))

                self.assertEqual(len(env.uploads), 1)
                source, target = env.uploads[0]
                self.assertEqual(source.name, f"amadeus-linux-{arch}")
                moved = [e for e in env.execs if "/usr/local/bin/amadeus" in e["command"]]
                self.assertEqual(len(moved), 1)
                self.assertIn(target, moved[0]["command"])
                self.assertIn("chmod 0755", moved[0]["command"])
                self.assertEqual(moved[0]["user"], "root")

    def test_install_without_a_binary_says_how_to_build_it(self):
        agent = make_agent(self.tmp, binary_dir=self.tmp / "nowhere")
        with self.assertRaises(FileNotFoundError) as ctx:
            asyncio.run(agent.install(FakeEnv()))
        self.assertIn("build.sh", str(ctx.exception))
        self.assertIn("amadeus-linux-amd64", str(ctx.exception))

    def test_install_rejects_an_unknown_architecture(self):
        agent = make_agent(self.tmp, binary_dir=make_binaries(self.tmp))
        with self.assertRaises(RuntimeError) as ctx:
            asyncio.run(agent.install(FakeEnv(machine="riscv64")))
        self.assertIn("riscv64", str(ctx.exception))

    def test_install_adds_ca_certificates_only_when_missing(self):
        agent = make_agent(self.tmp, binary_dir=make_binaries(self.tmp))
        present = FakeEnv(ca_present=True)
        asyncio.run(agent.install(present))
        self.assertFalse(any("package manager" in e["command"] or "command -v" in e["command"] for e in present.execs))

        missing = FakeEnv(ca_present=False)
        asyncio.run(agent.install(missing))
        # The fake reports no package manager, so nothing is installed, but the
        # adapter did go looking for one.
        self.assertTrue(any('command -v "$manager"' in e["command"] for e in missing.execs))

    # -- config files -----------------------------------------------------

    def test_generated_rosters_have_the_real_schema(self):
        accounts = yaml.safe_load(amadeus_agent.build_accounts_yaml())
        self.assertEqual(
            accounts,
            {
                "accounts": [
                    {
                        "id": "anthropic-bench",
                        "brand": "claude",
                        "auth": "api-key",
                        "secret_ref": "anthropic-key",
                        "active": True,
                    }
                ]
            },
        )
        agents = yaml.safe_load(amadeus_agent.build_agents_yaml())
        self.assertEqual(len(agents["agents"]), 1)
        agent = agents["agents"][0]
        self.assertEqual(agent["id"], "bench")
        self.assertEqual(agent["engine"], "native")
        self.assertEqual(agent["account_id"], accounts["accounts"][0]["id"])
        # The baseline carries no task or persona text.
        self.assertNotIn("persona", agent)
        self.assertNotIn("task", agent)
        # The key itself never belongs in a roster, only its file name.
        self.assertNotIn("sk-", amadeus_agent.build_accounts_yaml())

    def test_openai_rosters_use_the_codex_subscription_schema(self):
        accounts = yaml.safe_load(amadeus_agent.build_accounts_yaml("openai"))
        self.assertEqual(
            accounts,
            {
                "accounts": [
                    {
                        "id": "codex-bench",
                        "brand": "codex",
                        "auth": "subscription-cli",
                        "command": "codex",
                        "config_env": "CODEX_HOME",
                        "config_path": "/tmp/amadeus-home/codex-bench",
                        "active": True,
                    }
                ]
            },
        )
        agents = yaml.safe_load(amadeus_agent.build_agents_yaml("openai"))
        self.assertEqual(
            agents["agents"],
            [
                {
                    "id": "bench",
                    "name": "Bench",
                    "brand": "codex",
                    "account_id": "codex-bench",
                    "engine": "native",
                }
            ],
        )

    def test_openai_model_uses_a_supported_slug_without_provider_prefix(self):
        for slug in amadeus_agent.OPENAI_MODELS:
            with self.subTest(slug=slug):
                agent = make_agent(self.tmp, model=f"openai/{slug}", key=None)
                self.assertEqual(agent._model_for_amadeus(), slug)

        agent = make_agent(self.tmp, model=OPENAI_MODEL, key=None)
        self.assertEqual(agent._model_for_amadeus(), "gpt-6-luna")

    # -- run --------------------------------------------------------------

    def _run(self, instruction="fix the bug", **agent_kw):
        agent = make_agent(self.tmp, **agent_kw)
        env = FakeEnv()
        asyncio.run(agent.run(instruction, env, AgentContext()))
        return agent, env

    def test_run_builds_the_expected_command(self):
        _, env = self._run("do the thing")
        command = env.execs[-1]["command"]

        for fragment in [
            "/usr/local/bin/amadeus chat",
            "-agent bench",
            "-accounts /tmp/amadeus-home/accounts.yaml",
            "-agents /tmp/amadeus-home/agents.yaml",
            "-secrets-dir /tmp/amadeus-home/secrets",
            "-state-dir /tmp/amadeus-home/state",
            '-workdir "$PWD"',
            "-no-color",
            "-approval-mode full_auto",
            "-model claude-sonnet-5-5",
            "-usage-out /logs/agent/usage.json",
            "-p 'do the thing'",
            "tee /logs/agent/amadeus.txt",
        ]:
            self.assertIn(fragment, command)
        # The harbor provider prefix must not reach amadeus.
        self.assertNotIn("anthropic/claude", command)

    def test_instruction_is_passed_to_the_shell_safely(self):
        nasty = "it's \"quoted\" $(touch /pwned) `id`; rm -rf / && echo $HOME\nsecond line"
        _, env = self._run(nasty)
        command = env.execs[-1]["command"]

        self.assertIn(f"-p {shlex.quote(nasty)}", command)
        # What the shell would hand to amadeus as -p is exactly the instruction.
        tokens = shlex.split(command.split(" 2>&1 ")[0])
        self.assertEqual(tokens[tokens.index("-p") + 1], nasty)

    def test_api_key_travels_as_an_uploaded_file_only(self):
        _, env = self._run()

        for call in env.execs:
            self.assertNotIn(FAKE_KEY, call["command"])
            self.assertNotIn(FAKE_KEY, (call["env"] or {}).values())
            self.assertNotIn("ANTHROPIC_API_KEY", call["env"] or {})
        self.assertEqual(
            env.upload_contents.get("/tmp/amadeus-home/secrets/anthropic-key"),
            FAKE_KEY.encode(),
        )

    def test_anthropic_run_keeps_its_existing_auth_path(self):
        _, env = self._run()
        self.assertEqual(
            env.upload_contents,
            {"/tmp/amadeus-home/secrets/anthropic-key": FAKE_KEY.encode()},
        )
        self.assertNotIn("codex-bench", "\n".join(call["command"] for call in env.execs))

    def _write_codex_auth(self, path: Path, access_token: str = FAKE_ACCESS_TOKEN):
        path.write_text(
            json.dumps(
                {
                    "auth_mode": "chatgpt",
                    "tokens": {
                        "access_token": access_token,
                        "account_id": "account-test-id",
                        "refresh_token": FAKE_REFRESH_TOKEN,
                        "id_token": "id-token-test-sentinel",
                    },
                }
            ),
            encoding="utf-8",
        )

    def test_openai_auth_is_trimmed_uploaded_privately_and_never_put_in_exec(self):
        auth_file = self.tmp / "codex-auth.json"
        self._write_codex_auth(auth_file)
        agent = make_agent(
            self.tmp,
            key=None,
            model=OPENAI_MODEL,
            env={"CODEX_AUTH_FILE": str(auth_file)},
        )
        env = FakeEnv(default_user="1000")
        asyncio.run(agent.run("fix the bug", env, AgentContext()))

        uploaded = json.loads(env.upload_contents[CODEX_AUTH_PATH])
        self.assertEqual(
            uploaded,
            {
                "auth_mode": "chatgpt",
                "tokens": {
                    "access_token": FAKE_ACCESS_TOKEN,
                    "account_id": "account-test-id",
                },
            },
        )
        self.assertNotIn("refresh_token", uploaded["tokens"])
        commands = [call["command"] for call in env.execs]
        command_envs = [call["env"] or {} for call in env.execs]
        self.assertFalse(any(FAKE_ACCESS_TOKEN in command for command in commands))
        self.assertFalse(any(FAKE_ACCESS_TOKEN in str(values) for values in command_envs))
        self.assertTrue(any("chmod 600 /tmp/amadeus-home/codex-bench/auth.json" in command for command in commands))
        self.assertIn("-model gpt-6-luna", commands[-1])
        self.assertNotIn("openai/gpt-6-luna", commands[-1])

    def test_openai_auth_is_read_again_for_each_run(self):
        auth_file = self.tmp / "codex-auth.json"
        self._write_codex_auth(auth_file, "first-access-token-sentinel")
        agent = make_agent(
            self.tmp,
            key=None,
            model=OPENAI_MODEL,
            env={"CODEX_AUTH_FILE": str(auth_file)},
        )
        first_env = FakeEnv()
        asyncio.run(agent.run("first", first_env, AgentContext()))

        self._write_codex_auth(auth_file, "second-access-token-sentinel")
        second_env = FakeEnv()
        asyncio.run(agent.run("second", second_env, AgentContext()))

        self.assertEqual(
            json.loads(first_env.upload_contents[CODEX_AUTH_PATH])["tokens"]["access_token"],
            "first-access-token-sentinel",
        )
        self.assertEqual(
            json.loads(second_env.upload_contents[CODEX_AUTH_PATH])["tokens"]["access_token"],
            "second-access-token-sentinel",
        )

    def test_openai_auth_uses_the_documented_fallback_path(self):
        auth_file = self.tmp / ".amadeus-test" / "codex-1" / "auth.json"
        auth_file.parent.mkdir(parents=True)
        self._write_codex_auth(auth_file)
        agent = make_agent(self.tmp, key=None, model=OPENAI_MODEL)
        env = FakeEnv()
        get_env = agent._get_env

        def without_codex_override(name):
            return None if name == "CODEX_AUTH_FILE" else get_env(name)

        with mock.patch.object(Path, "home", return_value=self.tmp):
            with mock.patch.object(agent, "_get_env", side_effect=without_codex_override):
                asyncio.run(agent.run("fix the bug", env, AgentContext()))

        self.assertEqual(
            json.loads(env.upload_contents[CODEX_AUTH_PATH])["tokens"]["access_token"],
            FAKE_ACCESS_TOKEN,
        )

    def test_openai_auth_errors_do_not_echo_the_token_or_path(self):
        auth_file = self.tmp / "missing-auth.json"
        agent = make_agent(
            self.tmp,
            key=None,
            model=OPENAI_MODEL,
            env={"CODEX_AUTH_FILE": str(auth_file)},
        )
        with self.assertRaises(ValueError) as ctx:
            asyncio.run(agent.run("fix the bug", FakeEnv(), AgentContext()))
        self.assertNotIn(str(auth_file), str(ctx.exception))
        self.assertNotIn(FAKE_ACCESS_TOKEN, str(ctx.exception))

    def test_run_command_keeps_its_exit_code_through_tee(self):
        # The transcript is piped through tee; without pipefail a failed run
        # would exit 0 and Harbor would never classify it.
        _, env = self._run()
        self.assertTrue(env.execs[-1]["command"].startswith("set -o pipefail;"))

    def test_amadeus_provider_errors_are_classified(self):
        import re

        from harbor.agents.installed.base import (
            AgentAuthenticationError,
            ApiInternalServerError,
            ApiOverloadedError,
            ApiRateLimitError,
            ApiUsageLimitError,
        )

        def classify(text):
            hits = [p.exception for p in AmadeusAgent.ERROR_PATTERNS
                    if re.search(p.pattern, text, re.IGNORECASE)]
            return hits

        self.assertIn(ApiOverloadedError, classify("anthropic: sunucu aşırı yüklü (HTTP 529), tekrar dene: x"))
        self.assertNotIn(ApiInternalServerError, classify("anthropic: sunucu aşırı yüklü (HTTP 529), tekrar dene: x"))
        self.assertIn(ApiInternalServerError, classify("anthropic: HTTP 500: x"))
        self.assertIn(AgentAuthenticationError, classify("anthropic: kimlik reddedildi (HTTP 401): x"))
        self.assertIn(AgentAuthenticationError, classify("openai: kimlik reddedildi (HTTP 401) - codex login ile yenile: x"))
        self.assertIn(ApiInternalServerError, classify("openai: HTTP 500: x"))
        self.assertIn(ApiInternalServerError, classify("openai: HTTP 503: x"))
        self.assertIn(ApiRateLimitError, classify("openai: kota/hız sınırı (HTTP 429): retry later"))
        self.assertIn(ApiUsageLimitError, classify("openai: kota/hız sınırı (HTTP 429): usage_limit_reached"))

    def test_run_writes_both_rosters(self):
        _, env = self._run()
        config = next(c["command"] for c in env.execs if "accounts.yaml <<" in c["command"].replace("<< ", "<<"))
        self.assertIn(amadeus_agent.build_accounts_yaml(), config)
        self.assertIn(amadeus_agent.build_agents_yaml(), config)

    def test_run_requires_the_api_key_and_does_not_echo_anything_secret(self):
        agent = make_agent(self.tmp, key=None)
        # A host environment key would satisfy the agent; make sure none leaks in.
        import os

        saved = os.environ.pop("ANTHROPIC_API_KEY", None)
        try:
            with self.assertRaises(ValueError) as ctx:
                asyncio.run(agent.run("x", FakeEnv(), AgentContext()))
        finally:
            if saved is not None:
                os.environ["ANTHROPIC_API_KEY"] = saved
        self.assertIn("ANTHROPIC_API_KEY", str(ctx.exception))

    def test_run_rejects_a_non_anthropic_non_openai_provider(self):
        agent = make_agent(self.tmp, model="google/gemini-3")
        with self.assertRaises(ValueError):
            asyncio.run(agent.run("x", FakeEnv(), AgentContext()))

    def test_run_rejects_an_unlisted_openai_model(self):
        agent = make_agent(self.tmp, model="openai/gpt-5", key=None)
        with self.assertRaisesRegex(ValueError, "supported models"):
            asyncio.run(agent.run("x", FakeEnv(), AgentContext()))

    # -- results ----------------------------------------------------------

    def _usage(self, agent: AmadeusAgent, payload) -> AgentContext:
        path = agent.logs_dir / "usage.json"
        path.write_text(payload if isinstance(payload, str) else json.dumps(payload))
        context = AgentContext()
        agent.populate_context_post_run(context)
        return context

    def test_usage_file_fills_the_context(self):
        agent = make_agent(self.tmp)
        context = self._usage(
            agent,
            {
                "schema_version": 1,
                "session_id": "cli-1",
                "model": "claude-sonnet-5-5",
                "stop_reason": "end_turn",
                "turns": 7,
                "tool_calls": 6,
                "input_tokens": 1234,
                "output_tokens": 567,
                "cost_usd": 0.0421,
                "duration_ms": 9000,
                "error": "",
            },
        )
        self.assertEqual(context.n_input_tokens, 1234)
        self.assertEqual(context.n_output_tokens, 567)
        self.assertAlmostEqual(context.cost_usd, 0.0421)
        self.assertIsNone(context.n_cache_tokens)
        self.assertEqual(context.metadata["amadeus"]["turns"], 7)
        self.assertEqual(context.metadata["amadeus"]["stop_reason"], "end_turn")

    def test_v1_without_cache_fields_leaves_cache_unknown(self):
        agent = make_agent(self.tmp)
        context = self._usage(
            agent,
            {"schema_version": 1, "input_tokens": 10, "output_tokens": 5, "cost_usd": None},
        )
        self.assertIsNone(context.cost_usd)
        self.assertEqual(context.n_input_tokens, 10)
        self.assertIsNone(context.n_cache_tokens)

    def test_v2_cache_fields_follow_harbor_semantics(self):
        # Harbor: n_input_tokens includes the cache, n_cache_tokens is the cache
        # read (as its claude-code agent fills them). Amadeus's input_tokens is
        # the uncached part, so the context sums the three.
        agent = make_agent(self.tmp)
        context = self._usage(
            agent,
            {
                "schema_version": 2,
                "input_tokens": 10,
                "output_tokens": 5,
                "cache_read_input_tokens": 100,
                "cache_creation_input_tokens": 20,
                "cost_usd": None,
            },
        )
        self.assertIsNone(context.cost_usd)
        self.assertEqual(context.n_input_tokens, 130)
        self.assertEqual(context.n_cache_tokens, 100)
        self.assertEqual(context.n_output_tokens, 5)
        meta = context.metadata["amadeus"]
        self.assertEqual(meta["input_tokens"], 10)
        self.assertEqual(meta["cache_read_input_tokens"], 100)
        self.assertEqual(meta["cache_creation_input_tokens"], 20)

    def test_v2_with_zero_cache_reports_zero_not_unknown(self):
        agent = make_agent(self.tmp)
        context = self._usage(
            agent,
            {
                "schema_version": 2,
                "input_tokens": 40,
                "output_tokens": 5,
                "cache_read_input_tokens": 0,
                "cache_creation_input_tokens": 0,
                "cost_usd": None,
            },
        )
        self.assertEqual(context.n_input_tokens, 40)
        self.assertEqual(context.n_cache_tokens, 0)

    def test_old_guessed_cache_field_names_are_ignored(self):
        # cache_read_tokens / cache_write_tokens never existed in any schema.
        agent = make_agent(self.tmp)
        context = self._usage(
            agent,
            {"schema_version": 1, "input_tokens": 10, "output_tokens": 5,
             "cache_read_tokens": 100, "cache_write_tokens": 20},
        )
        self.assertIsNone(context.n_cache_tokens)
        self.assertEqual(context.n_input_tokens, 10)

    def test_missing_or_broken_usage_file_does_not_crash(self):
        agent = make_agent(self.tmp)
        empty = AgentContext()
        agent.populate_context_post_run(empty)  # no file
        self.assertTrue(empty.is_empty())

        for payload in ["not json {", "[1, 2]", "null"]:
            with self.subTest(payload=payload):
                self.assertTrue(self._usage(agent, payload).is_empty())

    def test_failed_turn_usage_is_still_reported(self):
        agent = make_agent(self.tmp)
        context = self._usage(
            agent,
            {
                "schema_version": 1,
                "stop_reason": "error",
                "input_tokens": 50,
                "output_tokens": 0,
                "cost_usd": None,
                "error": "anthropic: overloaded",
            },
        )
        self.assertEqual(context.n_input_tokens, 50)
        self.assertEqual(context.metadata["amadeus"]["error"], "anthropic: overloaded")


if __name__ == "__main__":
    unittest.main()
