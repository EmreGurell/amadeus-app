#!/usr/bin/env python3
"""Harbor job klasörlerinden karşılaştırma tablosu üretir.

    python3 bench/harbor/report.py [--exclude-task GÖREV ...] JOB_DİZİNİ [JOB_DİZİNİ ...]

Birden çok deneme: aynı görevin birden çok denemesi olabilir (aynı iş dizininde ya
da aynı ajana ait birden çok iş dizininde). Denemeler ajan + model bazında
birleştirilir. Özetteki geçme oranı, görev başına geçme oranlarının ortalamasıdır
(pass@1 tahmini); her görev eşit ağırlıktadır, deneme sayısı farklı olsa da.

Altyapı hatası (is_infra): NetworkConnectionError / RuntimeError her zaman; başka
bir hata yalnız ajan hiç çalışmadıysa (token yok, usage.json yok; ör. kurulum
adımı düştü). Bunlar orandan düşülür, ayrı sayılır. Zaman aşımı ve ajan
çalıştıktan sonra gelen hata (ör. ajanın kendi çöküşü) başarısızlıktır.
run_seq.sh aynı kuralı `--is-infra DİZİN` ile sorar.

Maliyet: ajan kendi maliyetini bildirdiyse o kullanılır. Bildirmediyse (Amadeus
native bildirmiyor) token sayısı x liste fiyatından TAHMİN edilir ve "~" ile
işaretlenir. Tahmin önbelleği bilir (deneme dizinindeki agent/usage.json ya da
Harbor bağlamındaki n_cache_tokens), ama Haiku 5.5'in 100 bin token üstü istek
zammını bilemez (istek başına döküm yok); uzun görevlerde gerçeğin altında
kalabilir.

--exclude-task GÖREV (tekrarlanabilir): görevi tablolardan ve oranlardan çıkarır
(ör. Apple işlemcili Mac'te çalışmayan qemu görevleri).

Yalnız standart kütüphane; sistem python3 (3.9) ile de çalışır.
"""

from __future__ import annotations

import argparse
import json
import sys
from datetime import datetime
from pathlib import Path

# USD / milyon token (giriş, çıkış). Kaynak: platform.claude.com/docs/en/about-claude/pricing, 12 Kas 2026.
PRICES = {
    "claude-haiku-5-5": (0.10, 0.50),
    "claude-sonnet-5-5": (2.00, 10.00),
    "claude-opus-5-5": (4.00, 20.00),
}

# Önbellek çarpanları, giriş fiyatına göre. Kaynak: Anthropic'in yayımlı
# fiyatlandırması (platform.claude.com/docs/en/build-with-claude/prompt-caching):
# önbellekten okuma 0,1x, önbelleğe yazma (5 dakikalık TTL) 1,25x. 1 saatlik
# TTL'nin yazma çarpanı 2x'tir; usage alanları TTL'yi ayırmadığı için burada
# 5 dakikalık varsayılır.
CACHE_READ_MULT = 0.1
CACHE_WRITE_MULT = 1.25

TIMEOUT_ERROR = "AgentTimeoutError"
ALWAYS_INFRA = ("NetworkConnectionError", "RuntimeError")


def is_infra(error: str | None, agent_ran: bool) -> bool:
    """Tek kural; hem rapor hem koşucu bunu kullanır."""
    if not error or error == TIMEOUT_ERROR:
        return False
    return error in ALWAYS_INFRA or not agent_ran


def _seconds(span: dict | None) -> float | None:
    if not span or not span.get("started_at") or not span.get("finished_at"):
        return None

    def fmt(s: str) -> datetime:
        return datetime.fromisoformat(s.replace("Z", "+00:00"))

    return (fmt(span["finished_at"]) - fmt(span["started_at"])).total_seconds()


def _int(v) -> int | None:
    if isinstance(v, bool) or not isinstance(v, int):
        return None
    return v


def _read_usage(trial_dir: Path) -> dict | None:
    """Amadeus'un kendi usage.json'u; Harbor bağlamından daha ayrıntılı."""
    path = trial_dir / "agent" / "usage.json"
    try:
        data = json.loads(path.read_text())
    except (OSError, ValueError):
        return None
    return data if isinstance(data, dict) else None


def token_breakdown(agent: dict, usage: dict | None) -> dict | None:
    """Önbelleksiz giriş / önbellek okuma / önbellek yazma / çıkış.

    usage.json varsa o kesindir (v1'de önbellek alanları yok → 0). Yoksa Harbor
    bağlamı: orada n_input_tokens önbelleği İÇERİR, n_cache_tokens önbellek
    okumasıdır (Harbor'ın claude-code ajanı böyle doldurur). Eski (v1) Amadeus
    sonuçlarında n_cache_tokens boştur ve n_input_tokens önbelleksiz girişin
    kendisidir; formül ikisini de doğru verir.
    """
    if usage is not None and _int(usage.get("input_tokens")) is not None:
        return {
            "uncached": usage["input_tokens"],
            "read": _int(usage.get("cache_read_input_tokens")) or 0,
            "write": _int(usage.get("cache_creation_input_tokens")) or 0,
            "out": _int(usage.get("output_tokens")) or 0,
        }
    n_in, n_out = _int(agent.get("n_input_tokens")), _int(agent.get("n_output_tokens"))
    if n_in is None or n_out is None:
        return None
    read = _int(agent.get("n_cache_tokens")) or 0
    meta = (agent.get("metadata") or {}).get("amadeus") or {}
    write = _int(meta.get("cache_creation_input_tokens")) or 0
    return {"uncached": max(n_in - read - write, 0), "read": read, "write": write, "out": n_out}


def estimate_cost(model: str, tokens: dict | None) -> float | None:
    if tokens is None or model not in PRICES:
        return None
    p_in, p_out = PRICES[model]
    return (
        tokens["uncached"] * p_in
        + tokens["read"] * p_in * CACHE_READ_MULT
        + tokens["write"] * p_in * CACHE_WRITE_MULT
        + tokens["out"] * p_out
    ) / 1e6


def load_trial(path: Path) -> dict:
    r = json.loads(path.read_text())
    agent = r.get("agent_result") or {}
    info = r.get("agent_info") or {}
    model = (info.get("model_info") or {}).get("name") or ""
    reward = ((r.get("verifier_result") or {}).get("rewards") or {}).get("reward")
    usage = _read_usage(path.parent)
    tokens = token_breakdown(agent, usage)
    agent_ran = usage is not None or bool(agent.get("n_input_tokens") or agent.get("n_output_tokens"))
    cost, estimated = agent.get("cost_usd"), False
    if cost is None:
        cost = estimate_cost(model, tokens)
        estimated = cost is not None
    error = (r.get("exception_info") or {}).get("exception_type")
    if r.get("exception_info") and not error:
        error = "bilinmeyen"
    return {
        "task": r.get("task_name") or path.parent.name.rsplit("__", 1)[0],
        "agent": info.get("name") or "?",
        "model": model,
        "passed": reward == 1.0,
        "error": error,
        "infra": is_infra(error, agent_ran),
        "timeout": error == TIMEOUT_ERROR,
        "tokens": tokens,
        "cost": cost,
        "cost_estimated": estimated,
        "agent_sec": _seconds(r.get("agent_execution")),
        "dir": str(path.parent.resolve()),
    }


def load_trials(job: Path) -> list[dict]:
    trials = []
    for p in sorted(job.glob("*/result.json")):
        try:
            trials.append(load_trial(p))
        except (ValueError, AttributeError, TypeError) as e:
            print(f"uyarı: {p} okunamadı, atlandı ({e})", file=sys.stderr)
    return trials


def dir_is_infra(stage: Path) -> bool:
    """Bir koşucu ara dizinindeki denemelerden biri altyapı hatasıysa True.
    Okunamayan sonuç da altyapı hatası sayılır (yarım yazılmış dosya)."""
    found = False
    for p in stage.glob("*__*/result.json"):
        found = True
        try:
            if load_trial(p)["infra"]:
                return True
        except (ValueError, AttributeError, TypeError):
            return True
    return not found


def group_trials(trials: list[dict], exclude: set[str]) -> dict:
    """{(ajan, model): {görev: [deneme, ...]}}, ekleme sırasıyla."""
    groups: dict = {}
    seen = set()
    for t in trials:
        if t["task"] in exclude or t["dir"] in seen:
            continue
        seen.add(t["dir"])
        groups.setdefault((t["agent"], t["model"]), {}).setdefault(t["task"], []).append(t)
    return groups


def task_stats(trials: list[dict]) -> dict:
    valid = [t for t in trials if not t["infra"]]
    passes = sum(t["passed"] for t in valid)
    costs = [t["cost"] for t in trials if t["cost"] is not None]
    return {
        "n": len(trials),
        "valid": len(valid),
        "infra": len(trials) - len(valid),
        "passes": passes,
        "timeouts": sum(t["timeout"] for t in valid),
        "rate": (passes / len(valid)) if valid else None,
        "cost_avg": (sum(costs) / len(costs)) if costs else None,
        "cost_estimated": any(t["cost_estimated"] for t in trials),
        "error": next((t["error"] for t in trials if t["infra"]), None),
    }


def summarize(tasks: dict) -> dict:
    trials = [t for ts in tasks.values() for t in ts]
    per_task = {name: task_stats(ts) for name, ts in tasks.items()}
    rates = [s["rate"] for s in per_task.values() if s["rate"] is not None]
    valid = [t for t in trials if not t["infra"]]
    costs = [t["cost"] for t in trials if t["cost"] is not None]
    secs = [t["agent_sec"] for t in valid if t["agent_sec"] is not None]
    passes = sum(t["passed"] for t in valid)
    toks = [t["tokens"] for t in trials if t["tokens"]]
    total = sum(costs)
    return {
        "tasks": len(per_task),
        "rated_tasks": len(rates),
        "pass_at_1": (sum(rates) / len(rates)) if rates else None,
        "all_pass": sum(1 for s in per_task.values() if s["valid"] and s["passes"] == s["valid"]),
        "trials": len(trials),
        "valid": len(valid),
        "passes": passes,
        "infra": len(trials) - len(valid),
        "min_k": min((s["valid"] for s in per_task.values()), default=0),
        "max_k": max((s["valid"] for s in per_task.values()), default=0),
        "cost_total": total if costs else None,
        "cost_known": len(costs),
        "cost_estimated": any(t["cost_estimated"] for t in trials),
        "cost_per_pass": (total / passes) if costs and passes else None,
        "sec_avg": (sum(secs) / len(secs)) if secs else None,
        "n_in": sum(x["uncached"] + x["read"] + x["write"] for x in toks),
        "n_read": sum(x["read"] for x in toks),
        "n_out": sum(x["out"] for x in toks),
        "per_task": per_task,
    }


# ----------------------------------------------------------------------
# biçim (Türkçe: ondalık virgül, binlik nokta)
# ----------------------------------------------------------------------

def _num(v: float, digits: int) -> str:
    return f"{v:,.{digits}f}".replace(",", "\0").replace(".", ",").replace("\0", ".")


def _money(v: float | None, est: bool) -> str:
    return "–" if v is None else f"{'~' if est else ''}{_num(v, 3)} $"


def _pct(v: float) -> str:
    return f"%{_num(v * 100, 0)}"


def cell(s: dict | None) -> str:
    if s is None or s["n"] == 0:
        return "yok"
    if s["valid"] == 0:
        return f"altyapı hatası ×{s['infra']} ({s['error']})"
    infra = f" (+{s['infra']} altyapı)" if s["infra"] else ""
    if s["valid"] == 1 and s["infra"] == 0:
        mark = "geçti" if s["passes"] else ("kaldı (zaman aşımı)" if s["timeouts"] else "kaldı")
        return f"{mark} · {_money(s['cost_avg'], s['cost_estimated'])}"
    timeout = f", {s['timeouts']} zaman aşımı" if s["timeouts"] else ""
    avg = "ort. " if s["n"] > 1 else ""
    return (f"{s['passes']}/{s['valid']} geçti{timeout}{infra} · "
            f"{avg}{_money(s['cost_avg'], s['cost_estimated'])}")


def render(groups: dict, exclude: set[str]) -> str:
    lines = []
    summaries = {key: summarize(tasks) for key, tasks in groups.items()}
    models = {m for _, m in groups}
    multi = any(s["max_k"] > 1 for s in summaries.values())

    def label(key) -> str:
        return key[0] if len(models) == 1 else f"{key[0]} ({key[1]})"

    lines.append("| Ajan | Model | Geçme oranı (pass@1) | Her denemede geçen | Deneme | Altyapı hatası "
                 "| Toplam $ | Geçen deneme başına $ | Ort. ajan süresi | Giriş token (önb. dahil) "
                 "| Önbellekten okunan | Çıkış token |")
    lines.append("|---|---|---|---|---|---|---|---|---|---|---|---|")
    for key, s in summaries.items():
        if s["pass_at_1"] is None:
            rate = "–"
        elif multi:
            rate = f"{_pct(s['pass_at_1'])} ({s['rated_tasks']} görev)"
        else:
            rate = f"{s['passes']}/{s['valid']} ({_pct(s['pass_at_1'])})"
        k = f"{s['min_k']}" if s["min_k"] == s["max_k"] else f"{s['min_k']}–{s['max_k']}"
        sec = "–" if s["sec_avg"] is None else f"{s['sec_avg']:.0f} sn"
        partial = "" if s["cost_known"] == s["trials"] else f" ({s['cost_known']}/{s['trials']} deneme)"
        lines.append(
            f"| {key[0]} | {key[1]} | {rate} | {s['all_pass']}/{s['rated_tasks']} | "
            f"{s['valid']} ({k}/görev) | {s['infra']} | "
            f"{_money(s['cost_total'], s['cost_estimated'])}{partial} | "
            f"{_money(s['cost_per_pass'], s['cost_estimated'])} | {sec} | "
            f"{_num(s['n_in'], 0)} | {_num(s['n_read'], 0)} | {_num(s['n_out'], 0)} |"
        )

    tasks = sorted({t for tasks in groups.values() for t in tasks})
    lines.append("")
    lines.append("| Görev | " + " | ".join(label(k) for k in groups) + " |")
    lines.append("|---|" + "---|" * len(groups))
    for task in tasks:
        cells = [cell(summaries[k]["per_task"].get(task)) for k in groups]
        lines.append(f"| {task} | " + " | ".join(cells) + " |")

    notes = []
    if exclude:
        notes.append("Hariç tutulan görevler: " + ", ".join(sorted(exclude)) + ".")
    if any(s["cost_estimated"] for s in summaries.values()):
        notes.append("~ : maliyet ajan tarafından bildirilmedi, token x liste fiyatından tahmin "
                     f"(önbellek okuma {_num(CACHE_READ_MULT, 1)}x, yazma {_num(CACHE_WRITE_MULT, 2)}x).")
    rated = {k: {t for t, c in s["per_task"].items() if c and c["valid"]} for k, s in summaries.items()}
    if len({frozenset(v) for v in rated.values()}) > 1:
        common = set.intersection(*rated.values()) if rated else set()
        parts = "; ".join(f"{label(k)}: {', '.join(sorted(v - common)) or '–'}" for k, v in rated.items())
        notes.append("UYARI: ajanların geçerli denemesi olan görev kümeleri farklı, oranlar aynı küme üzerinden "
                     f"değil. Ortak küme dışında kalanlar: {parts}. Adil kıyas için --exclude-task kullan.")
    if multi:
        notes.append("Geçme oranı: görev başına geçen/geçerli deneme oranlarının ortalaması. "
                     "Altyapı hatalı denemeler orana girmez; zaman aşımı ve ajan çalıştıktan sonraki hata başarısızlık sayılır.")
    if notes:
        lines.append("")
        lines.extend(notes)
    return "\n".join(lines)


def main(argv: list[str]) -> int:
    ap = argparse.ArgumentParser(description=__doc__.split("\n\n")[0],
                                 formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("jobs", nargs="*", type=Path, help="Harbor iş dizinleri")
    ap.add_argument("--is-infra", type=Path, metavar="DİZİN",
                    help="koşucu için: dizindeki deneme altyapı hatasıysa çıkış 0, değilse 1")
    ap.add_argument("--exclude-task", action="append", default=[], metavar="GÖREV",
                    help="görevi tablolardan ve oranlardan çıkar (tekrarlanabilir)")
    args = ap.parse_args(argv)
    if args.is_infra is not None:
        return 0 if dir_is_infra(args.is_infra) else 1
    if not args.jobs:
        print(__doc__)
        return 2

    trials = [t for job in args.jobs for t in load_trials(job)]
    exclude = set(args.exclude_task)
    groups = group_trials(trials, exclude)
    if not groups:
        print("Hiç sonuç bulunamadı.")
        return 1
    print(render(groups, exclude))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
