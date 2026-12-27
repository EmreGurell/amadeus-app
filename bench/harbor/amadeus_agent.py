"""Harbor installed-agent adapter for Amadeus's native loop.

Measures what `amadeus chat` does today, inside a task container. It adds no
hint about tasks or datasets: the prompt the model gets is the task instruction,
and the system prompt is whatever the native engine already builds.

Use (from the repo root, see bench/harbor/README.md):

    PYTHONPATH=bench/harbor harbor run -d terminal-bench-sample@2.0 \
        -a amadeus_agent:AmadeusAgent -m anthropic/claude-sonnet-5-5
"""

from __future__ import annotations

import json
import shlex
from pathlib import Path
from typing import Any, override

from harbor.agents.installed.base import (
    ApiInternalServerError,
    ApiOverloadedError,
    ApiRateLimitError,
    ApiUsageLimitError,
    AgentAuthenticationError,
    BaseInstalledAgent,
    ErrorPattern,
    with_prompt_template,
)
from harbor.environments.base import BaseEnvironment
from harbor.models.agent.context import AgentContext

AGENT_NAME = "amadeus"

# Everything the per-trial Amadeus home needs. The values are constants, so they
# are safe to splice into a shell heredoc.
AMADEUS_HOME = "/tmp/amadeus-home"
ANTHROPIC_ACCOUNT_ID = "anthropic-bench"
CODEX_ACCOUNT_ID = "codex-bench"
AGENT_ID = "bench"
SECRET_REF = "anthropic-key"  # file name under <home>/secrets, never the key
CODEX_HOME = f"{AMADEUS_HOME}/codex-bench"
BINARY_PATH = "/usr/local/bin/amadeus"
UPLOAD_PATH = "/tmp/amadeus-upload"
USAGE_FILE = "usage.json"
TRANSCRIPT_FILE = "amadeus.txt"
OPENAI_MODELS = ("gpt-6-luna", "gpt-5.6-terra", "gpt-5.6-luna")
# usage.json versions this adapter understands. 2 added the cache counters.
KNOWN_USAGE_SCHEMAS = (1, 2)

_ARCH_BY_MACHINE = {
    "x86_64": "amd64",
    "amd64": "amd64",
    "aarch64": "arm64",
    "arm64": "arm64",
}

_DEFAULT_BINARY_DIR = Path(__file__).resolve().parent / "dist"


def build_accounts_yaml(provider: str = "anthropic") -> str:
    """Build the single-account roster for the selected native provider."""
    if provider == "anthropic":
        return (
            "accounts:\n"
            f"  - id: {ANTHROPIC_ACCOUNT_ID}\n"
            "    brand: claude\n"
            "    auth: api-key\n"
            f"    secret_ref: {SECRET_REF}\n"
            "    active: true\n"
        )
    if provider == "openai":
        return (
            "accounts:\n"
            f"  - id: {CODEX_ACCOUNT_ID}\n"
            "    brand: codex\n"
            "    auth: subscription-cli\n"
            "    command: codex\n"
            "    config_env: CODEX_HOME\n"
            f"    config_path: {CODEX_HOME}\n"
            "    active: true\n"
        )
    raise ValueError(f"Unsupported Amadeus provider {provider!r}")


def build_agents_yaml(provider: str = "anthropic") -> str:
    """One agent, pinned to the selected account, on the native engine.

    No persona and no task text: this is the baseline. The approval mode is the
    `-approval-mode` flag's job, so it is not duplicated here.
    """
    if provider == "anthropic":
        brand, account_id = "claude", ANTHROPIC_ACCOUNT_ID
    elif provider == "openai":
        brand, account_id = "codex", CODEX_ACCOUNT_ID
    else:
        raise ValueError(f"Unsupported Amadeus provider {provider!r}")
    return (
        "agents:\n"
        f"  - id: {AGENT_ID}\n"
        "    name: Bench\n"
        f"    brand: {brand}\n"
        f"    account_id: {account_id}\n"
        "    engine: native\n"
    )


def _int_or_none(value: Any) -> int | None:
    if isinstance(value, bool) or not isinstance(value, int):
        return None
    return value


def _float_or_none(value: Any) -> float | None:
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        return None
    return float(value)


class AmadeusAgent(BaseInstalledAgent):
    """Runs `amadeus chat -p` with the native engine inside the container."""

    # Amadeus's Anthropic adapter words its failures in Turkish with the HTTP
    # status (internal/harness/provider/anthropic), and the OpenAI adapter uses
    # its own Turkish status messages. Harbor's stock patterns do not cover
    # those consistently, so classify them for retry policy.
    ERROR_PATTERNS = [
        *BaseInstalledAgent.ERROR_PATTERNS,
        ErrorPattern(r"anthropic: .*HTTP 5(?!29)\d\d", ApiInternalServerError),
        ErrorPattern(r"anthropic: .*HTTP 529", ApiOverloadedError),
        ErrorPattern(r"kimlik reddedildi", AgentAuthenticationError),
        ErrorPattern(r"openai: kimlik reddedildi \(HTTP 40[13]\)", AgentAuthenticationError),
        ErrorPattern(r"openai: .*HTTP 5\d\d", ApiInternalServerError),
        ErrorPattern(
            r"openai: kota/hız sınırı \(HTTP 429\).*(?:usage_limit_reached|insufficient_quota)",
            ApiUsageLimitError,
        ),
        ErrorPattern(r"openai: kota/hız sınırı \(HTTP 429\)", ApiRateLimitError),
    ]

    def __init__(self, *args: Any, binary_dir: str | Path | None = None, **kwargs: Any):
        super().__init__(*args, **kwargs)
        self._binary_dir_override = Path(binary_dir) if binary_dir else None

    @staticmethod
    @override
    def name() -> str:
        return AGENT_NAME

    @override
    def get_version_command(self) -> str | None:
        return f"{BINARY_PATH} version"

    @property
    def _binary_dir(self) -> Path:
        if self._binary_dir_override is not None:
            return self._binary_dir_override
        from_env = self._get_env("AMADEUS_BINARY_DIR")
        return Path(from_env) if from_env else _DEFAULT_BINARY_DIR

    # ------------------------------------------------------------------
    # install
    # ------------------------------------------------------------------

    @override
    async def install(self, environment: BaseEnvironment) -> None:
        probe = await environment.exec(command="uname -m", user="root")
        machine = (probe.stdout or "").strip()
        arch = _ARCH_BY_MACHINE.get(machine)
        if arch is None:
            raise RuntimeError(
                f"Unsupported container architecture {machine!r} "
                f"(supported: {', '.join(sorted(_ARCH_BY_MACHINE))})"
            )

        binary = self._binary_dir / f"amadeus-linux-{arch}"
        if not binary.is_file():
            raise FileNotFoundError(
                f"{binary} not found. Build the Linux binaries first: "
                "bench/harbor/build.sh (or point AMADEUS_BINARY_DIR / "
                "--ak binary_dir=... at a directory that has them)."
            )

        await environment.upload_file(binary, UPLOAD_PATH)
        await self.exec_as_root(
            environment,
            command=(
                f"cp {UPLOAD_PATH} {BINARY_PATH} && "
                f"chmod 0755 {BINARY_PATH} && rm -f {UPLOAD_PATH}"
            ),
        )
        await self._ensure_ca_certificates(environment)

    async def _ensure_ca_certificates(self, environment: BaseEnvironment) -> None:
        """TLS to the API needs a root store; some task images ship without one."""
        check = await environment.exec(
            command=(
                "test -s /etc/ssl/certs/ca-certificates.crt || "
                "test -s /etc/pki/tls/certs/ca-bundle.crt || "
                "test -s /etc/ssl/cert.pem"
            ),
            user="root",
        )
        if check.return_code != 0:
            await self.ensure_system_dependencies(environment, ("ca_certificates",))

    # ------------------------------------------------------------------
    # run
    # ------------------------------------------------------------------

    def _parse_model(self) -> tuple[str, str]:
        if not self.model_name:
            raise ValueError(
                "Model name must be in the format anthropic/<model> or openai/<model>"
            )
        provider, sep, model = self.model_name.partition("/")
        if not sep or not model:
            raise ValueError(
                f"Model name {self.model_name!r} must be in the format "
                "anthropic/<model> or openai/<model>"
            )
        if provider == "anthropic":
            return provider, model
        if provider == "openai":
            if model not in OPENAI_MODELS:
                raise ValueError(
                    f"Unsupported OpenAI model {model!r}; supported models: "
                    f"{', '.join(OPENAI_MODELS)}"
                )
            return provider, model
        raise ValueError(
            f"AmadeusAgent supports anthropic/<model> and openai/<model>, got provider {provider!r}"
        )

    def _model_for_amadeus(self) -> str:
        return self._parse_model()[1]

    def _api_key(self) -> str:
        key = self._get_env("ANTHROPIC_API_KEY")
        if not key:
            raise ValueError(
                "ANTHROPIC_API_KEY is not set. Export it in the shell that runs "
                "`harbor run` (not via --ae: that would put it in the environment "
                "of every command the agent runs)."
            )
        return key

    def _codex_auth_json(self) -> str:
        """Read and trim the host Codex auth file for this trial only."""
        configured_path = self._get_env("CODEX_AUTH_FILE")
        auth_path = (
            Path(configured_path).expanduser()
            if configured_path
            else Path.home() / ".amadeus-test" / "codex-1" / "auth.json"
        )
        try:
            auth = json.loads(auth_path.read_text(encoding="utf-8"))
        except (OSError, UnicodeError, json.JSONDecodeError):
            raise ValueError("Codex auth dosyası okunamadı veya geçerli JSON değil") from None

        if not isinstance(auth, dict):
            raise ValueError("Codex auth dosyası geçerli bir ChatGPT abonelik kaydı değil")
        auth_mode = auth.get("auth_mode")
        if auth_mode not in (None, "", "chatgpt"):
            raise ValueError("Codex auth dosyası ChatGPT aboneliğine ait değil")
        tokens = auth.get("tokens")
        if not isinstance(tokens, dict):
            raise ValueError("Codex auth dosyasında access_token yok")
        access_token = tokens.get("access_token")
        if not isinstance(access_token, str) or not access_token.strip():
            raise ValueError("Codex auth dosyasında access_token yok")

        # The native OpenAI provider only reads these fields. In particular,
        # never copy refresh_token or id_token into the task container.
        trimmed_tokens: dict[str, str] = {"access_token": access_token}
        account_id = tokens.get("account_id")
        if account_id is not None:
            if not isinstance(account_id, str):
                raise ValueError("Codex auth dosyasındaki account_id geçersiz")
            trimmed_tokens["account_id"] = account_id
        trimmed: dict[str, Any] = {"tokens": trimmed_tokens}
        if auth_mode:
            trimmed["auth_mode"] = auth_mode
        return json.dumps(trimmed, ensure_ascii=False)

    def build_run_command(self, instruction: str, model: str) -> str:
        home = AMADEUS_HOME
        logs = str(self.environment_logs_dir)
        argv = [
            BINARY_PATH,
            "chat",
            "-agent", AGENT_ID,
            "-accounts", f"{home}/accounts.yaml",
            "-agents", f"{home}/agents.yaml",
            "-secrets-dir", f"{home}/secrets",
            "-state-dir", f"{home}/state",
            "-workdir", '"$PWD"',  # the task's own working directory
            "-no-color",
            "-approval-mode", "full_auto",
            "-model", shlex.quote(model),
            "-usage-out", f"{logs}/{USAGE_FILE}",
            "-p", shlex.quote(instruction),
        ]
        # stdout and stderr are merged into one transcript. They stay on the
        # exec's own streams too (tee), because Harbor classifies provider
        # errors (rate limit, auth, ...) from them and retry policy depends on it.
        return f"{' '.join(argv)} 2>&1 | tee {logs}/{TRANSCRIPT_FILE}"

    @with_prompt_template
    async def run(
        self,
        instruction: str,
        environment: BaseEnvironment,
        context: AgentContext,
    ) -> None:
        provider, model = self._parse_model()
        api_key = self._api_key() if provider == "anthropic" else None
        codex_auth = self._codex_auth_json() if provider == "openai" else None
        logs = str(self.environment_logs_dir)

        # Credentials are uploaded as files, never passed through an exec:
        # Harbor's Docker environment turns an exec's env into
        # `docker compose exec -e NAME=value`, which exposes them in process lists.
        setup_dirs = f"{AMADEUS_HOME}/secrets {AMADEUS_HOME}/state"
        if provider == "openai":
            setup_dirs += f" {CODEX_HOME}"
        await self.exec_as_agent(
            environment,
            command=(
                "umask 077 && "
                f"mkdir -p {setup_dirs}"
            ),
            timeout_sec=30,
        )
        if provider == "anthropic":
            await self._upload_config_text(
                environment,
                content=api_key or "",
                remote_path=f"{AMADEUS_HOME}/secrets/{SECRET_REF}",
                filename=SECRET_REF,
            )
        else:
            auth_path = f"{CODEX_HOME}/auth.json"
            await self._upload_config_text(
                environment,
                content=codex_auth or "",
                remote_path=auth_path,
                filename="auth.json",
            )
            # _upload_config_text applies private permissions when the
            # environment has a default user. Keep the file at 0600 in every
            # environment without putting credential contents in a command.
            await self.exec_as_root(
                environment,
                command=f"chmod 600 {shlex.quote(auth_path)}",
            )

        await self.exec_as_agent(
            environment,
            command=(
                f"mkdir -p {AMADEUS_HOME} {logs} && "
                f"cat > {AMADEUS_HOME}/accounts.yaml << 'AMADEUS_EOF'\n"
                f"{build_accounts_yaml(provider)}AMADEUS_EOF\n"
                f"cat > {AMADEUS_HOME}/agents.yaml << 'AMADEUS_EOF'\n"
                f"{build_agents_yaml(provider)}AMADEUS_EOF"
            ),
            timeout_sec=30,
        )

        await self.exec_as_agent(environment, command=self.build_run_command(instruction, model))

    # ------------------------------------------------------------------
    # results
    # ------------------------------------------------------------------

    @override
    def populate_context_post_run(self, context: AgentContext) -> None:
        path = self.logs_dir / USAGE_FILE
        if not path.exists():
            return
        try:
            data = json.loads(path.read_text())
        except (OSError, ValueError) as exc:
            self.logger.debug(f"Could not read {path}: {exc}")
            return
        if not isinstance(data, dict):
            return
        if data.get("schema_version") not in KNOWN_USAGE_SCHEMAS:
            self.logger.warning(
                f"Unexpected {USAGE_FILE} schema_version {data.get('schema_version')!r}; "
                "reading the fields it shares with versions 1-2"
            )

        uncached = _int_or_none(data.get("input_tokens"))
        cache_read = _int_or_none(data.get("cache_read_input_tokens"))
        cache_write = _int_or_none(data.get("cache_creation_input_tokens"))
        context.n_output_tokens = _int_or_none(data.get("output_tokens"))
        # null stays null: Amadeus's Anthropic adapter does not price runs, and
        # inventing a number here would hide that.
        context.cost_usd = _float_or_none(data.get("cost_usd"))

        if cache_read is None and cache_write is None:
            # Version 1: the cache was not measured. input_tokens is all we
            # know; leave n_cache_tokens unknown rather than claiming 0.
            context.n_input_tokens = uncached
        else:
            # Version 2. Harbor's n_input_tokens INCLUDES cache tokens and
            # n_cache_tokens is the cache read, which is how its own claude-code
            # agent fills them (input + cache read + cache creation). Amadeus's
            # input_tokens is the uncached part only, so it is summed here; the
            # raw split stays in metadata for anyone pricing the run.
            if uncached is not None:
                context.n_input_tokens = uncached + (cache_read or 0) + (cache_write or 0)
            context.n_cache_tokens = cache_read or 0

        context.metadata = {
            "amadeus": {
                key: data.get(key)
                for key in (
                    "schema_version",
                    "session_id",
                    "input_tokens",
                    "cache_read_input_tokens",
                    "cache_creation_input_tokens",
                    "model",
                    "stop_reason",
                    "turns",
                    "tool_calls",
                    "duration_ms",
                    "error",
                    # Added within schema 2 (H2.10); absent from older
                    # binaries, which never retried, so it reads as None.
                    "provider_retries",
                )
            }
        }
