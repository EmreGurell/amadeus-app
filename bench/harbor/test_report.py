"""report.py birim testleri: sahte Harbor iş dizinleri tmp'de.

    cd bench/harbor && python3 -m unittest test_report
"""

from __future__ import annotations

import io
import json
import tempfile
import unittest
from contextlib import redirect_stdout
from pathlib import Path

import report

MODEL = "claude-haiku-5-5"


def write_trial(job: Path, name: str, task: str, agent: str, *, reward=1.0, error=None,
                n_in=1000, n_out=100, n_cache=None, cost=None, usage=None, model=MODEL):
    d = job / name
    d.mkdir(parents=True)
    result = {
        "task_name": task,
        "agent_info": {"name": agent, "model_info": {"name": model, "provider": "anthropic"}},
        "agent_result": {
            "n_input_tokens": n_in, "n_output_tokens": n_out,
            "n_cache_tokens": n_cache, "cost_usd": cost,
        },
        "verifier_result": None if reward is None else {"rewards": {"reward": reward}},
        "exception_info": {"exception_type": error} if error else None,
        "agent_execution": {"started_at": "2026-11-12T10:00:00Z", "finished_at": "2026-11-12T10:01:00Z"},
    }
    (d / "result.json").write_text(json.dumps(result))
    if usage is not None:
        (d / "agent").mkdir()
        (d / "agent" / "usage.json").write_text(json.dumps(usage))


def run(*argv) -> tuple[int, str]:
    buf = io.StringIO()
    with redirect_stdout(buf):
        code = report.main([str(a) for a in argv])
    return code, buf.getvalue()


def row(out: str, first: str) -> str:
    return next(line for line in out.splitlines() if line.startswith(f"| {first} |"))


class ReportTest(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.tmp = Path(self._tmp.name)

    def tearDown(self):
        self._tmp.cleanup()

    def test_trials_from_several_job_dirs_merge_per_agent(self):
        a, b = self.tmp / "seq-amadeus", self.tmp / "h12-amadeus"
        write_trial(a, "t1__x", "t1", "amadeus", reward=1.0)
        write_trial(a, "t2__x", "t2", "amadeus", reward=0.0)
        write_trial(b, "t1__y", "t1", "amadeus", reward=0.0)
        write_trial(b, "t2__y", "t2", "amadeus", reward=0.0)
        write_trial(b, "t1__z", "t1", "amadeus", reward=1.0)  # same dir, third try

        code, out = run(a, b)
        self.assertEqual(code, 0)
        self.assertIn("| t1 | 2/3 geçti · ort. ~", row(out, "t1"))
        self.assertIn("0/2 geçti", row(out, "t2"))
        summary = row(out, "amadeus")
        # pass@1 = mean(2/3, 0/2) = 33 %; t2 never passed, t1 not every time.
        self.assertIn("%33 (2 görev)", summary)
        self.assertIn("| 0/2 |", summary)
        self.assertIn("5 (2–3/görev)", summary)

    def test_single_trial_output_stays_simple(self):
        job = self.tmp / "job"
        write_trial(job, "t1__a", "t1", "claude-code", reward=1.0, cost=0.0123)
        write_trial(job, "t2__a", "t2", "claude-code", reward=0.0, cost=0.002)
        _, out = run(job)
        self.assertIn("| t1 | geçti · 0,012 $ |", out)
        self.assertIn("| t2 | kaldı · 0,002 $ |", out)
        self.assertIn("| 1/2 (%50) |", row(out, "claude-code"))
        self.assertNotIn("ort.", out)
        self.assertNotIn("~", out)

    def test_infra_errors_leave_the_rate_and_timeouts_count_as_failures(self):
        job = self.tmp / "job"
        write_trial(job, "t1__a", "t1", "terminus-2", reward=1.0)
        write_trial(job, "t1__b", "t1", "terminus-2", reward=None, error="NetworkConnectionError")
        write_trial(job, "t1__c", "t1", "terminus-2", reward=0.0, error="AgentTimeoutError")
        write_trial(job, "t2__a", "t2", "terminus-2", reward=None, error="RuntimeError",
                    n_in=None, n_out=None)

        _, out = run(job)
        self.assertIn("1/2 geçti, 1 zaman aşımı (+1 altyapı)", row(out, "t1"))
        self.assertIn("altyapı hatası ×1 (RuntimeError)", row(out, "t2"))
        summary = row(out, "terminus-2")
        # Only t1 is rated: 1 pass out of 2 valid tries.
        self.assertIn("%50 (1 görev)", summary)
        self.assertIn("| 2 |", summary)  # two infra failures

    def test_agent_crash_after_running_is_a_failure_but_a_setup_crash_is_infra(self):
        job = self.tmp / "job"
        # The agent ran (tokens) and then exited non-zero: its own failure.
        write_trial(job, "t1__a", "t1", "amadeus", reward=0.0, error="NonZeroAgentExitCodeError")
        # Setup died before the agent produced anything: not the agent's fault.
        write_trial(job, "t2__a", "t2", "amadeus", reward=None, error="NonZeroAgentExitCodeError",
                    n_in=None, n_out=None)
        _, out = run(job)
        self.assertIn("kaldı", row(out, "t1"))
        self.assertIn("altyapı hatası ×1 (NonZeroAgentExitCodeError)", row(out, "t2"))
        self.assertEqual(0, run("--is-infra", self.tmp / "nope")[0])  # no results at all: infra

    def test_is_infra_flag_matches_the_report_rule(self):
        ran, setup, clean = self.tmp / "ran", self.tmp / "setup", self.tmp / "clean"
        write_trial(ran, "t1__a", "t1", "amadeus", reward=0.0, error="NonZeroAgentExitCodeError")
        write_trial(setup, "t1__a", "t1", "amadeus", reward=None, error="NonZeroAgentExitCodeError",
                    n_in=None, n_out=None)
        write_trial(clean, "t1__a", "t1", "amadeus", reward=0.0, error="AgentTimeoutError")
        self.assertEqual(1, run("--is-infra", ran)[0])
        self.assertEqual(0, run("--is-infra", setup)[0])
        self.assertEqual(1, run("--is-infra", clean)[0])
        (clean / "t1__a" / "result.json").write_text("{half")
        self.assertEqual(0, run("--is-infra", clean)[0])

    def test_unequal_task_sets_are_called_out(self):
        a, b = self.tmp / "a", self.tmp / "b"
        write_trial(a, "t1__a", "t1", "amadeus", reward=1.0)
        write_trial(a, "t2__a", "t2", "amadeus", reward=0.0)
        write_trial(b, "t1__a", "t1", "claude-code", reward=1.0)
        write_trial(b, "t2__a", "t2", "claude-code", reward=None, error="RuntimeError", n_in=None, n_out=None)
        _, out = run(a, b)
        self.assertIn("UYARI: ajanların geçerli denemesi olan görev kümeleri farklı", out)
        _, out = run("--exclude-task", "t2", a, b)
        self.assertNotIn("UYARI", out)

    def test_missing_task_name_and_broken_json_do_not_crash(self):
        job = self.tmp / "job"
        write_trial(job, "t1__a", "t1", "amadeus", reward=1.0)
        r = json.loads((job / "t1__a" / "result.json").read_text()); r["task_name"] = None
        (job / "t1__a" / "result.json").write_text(json.dumps(r))
        (job / "t9__z").mkdir(); (job / "t9__z" / "result.json").write_text("[1, 2")
        code, out = run(job)
        self.assertEqual(0, code)
        self.assertIn("geçti", row(out, "t1"))

    def test_exclude_task_drops_it_everywhere(self):
        job = self.tmp / "job"
        write_trial(job, "t1__a", "t1", "amadeus", reward=1.0)
        write_trial(job, "qemu-startup__a", "qemu-startup", "amadeus", reward=0.0)
        _, out = run("--exclude-task", "qemu-startup", job)
        self.assertNotIn("| qemu-startup |", out)
        self.assertIn("| 1/1 (%100) |", row(out, "amadeus"))
        self.assertIn("Hariç tutulan görevler: qemu-startup.", out)

    def test_reported_cost_wins_over_the_estimate(self):
        job = self.tmp / "job"
        write_trial(job, "t1__a", "t1", "claude-code", n_in=10**6, n_out=0, cost=0.5)
        _, out = run(job)
        self.assertIn("geçti · 0,500 $", out)

    def test_estimate_prices_cache_from_usage_json(self):
        # usage.json v2: 1M uncached + 1M cache read + 1M cache write + 1M out.
        # haiku: 0.10 + 0.10*0.1 + 0.10*1.25 + 0.50 = 0.735 $
        job = self.tmp / "job"
        write_trial(job, "t1__a", "t1", "amadeus", n_in=3 * 10**6, n_cache=10**6, n_out=10**6,
                    usage={"schema_version": 2, "input_tokens": 10**6, "output_tokens": 10**6,
                           "cache_read_input_tokens": 10**6,
                           "cache_creation_input_tokens": 10**6})
        _, out = run(job)
        self.assertIn("geçti · ~0,735 $", out)

    def test_estimate_from_harbor_context_treats_input_as_including_cache(self):
        # No usage.json, no reported cost: n_input includes the 1M cache read.
        # 1M uncached * 0.10 + 1M read * 0.01 + 0 out = 0.11 $
        job = self.tmp / "job"
        write_trial(job, "t1__a", "t1", "x", n_in=2 * 10**6, n_cache=10**6, n_out=0)
        _, out = run(job)
        self.assertIn("geçti · ~0,110 $", out)

    def test_v1_usage_estimate_is_unchanged(self):
        # v1 Amadeus: n_input is the uncached input, no cache fields.
        job = self.tmp / "job"
        write_trial(job, "t1__a", "t1", "amadeus", n_in=10**6, n_out=10**6,
                    usage={"schema_version": 1, "input_tokens": 10**6, "output_tokens": 10**6})
        _, out = run(job)
        self.assertIn("geçti · ~0,600 $", out)

    def test_unknown_model_has_no_estimate(self):
        job = self.tmp / "job"
        write_trial(job, "t1__a", "t1", "amadeus", model="mystery-1")
        _, out = run(job)
        self.assertIn("geçti · – |", out)

    def test_agents_with_different_models_are_separate_groups(self):
        job = self.tmp / "job"
        write_trial(job, "t1__a", "t1", "amadeus", model="claude-haiku-5-5")
        write_trial(job, "t1__b", "t1", "amadeus", model="claude-sonnet-5-5", reward=0.0)
        _, out = run(job)
        self.assertIn("amadeus (claude-haiku-5-5) | amadeus (claude-sonnet-5-5)", out)

    def test_same_dir_given_twice_is_counted_once(self):
        job = self.tmp / "job"
        write_trial(job, "t1__a", "t1", "amadeus")
        _, out = run(job, job)
        self.assertIn("| t1 | geçti", out)

    def test_no_results(self):
        code, out = run(self.tmp)
        self.assertEqual(code, 1)
        self.assertIn("Hiç sonuç", out)


if __name__ == "__main__":
    unittest.main()
