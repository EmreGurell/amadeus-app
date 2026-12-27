#!/usr/bin/env python3
"""Read-only MCP facade for the obsidian-second-brain vault tools."""

from __future__ import annotations

import importlib
import json
import math
import os
import re
import sys
from pathlib import Path
from types import ModuleType
from typing import Any, Collection


PLUGIN_ROOT_ENV = "OBSIDIAN_SB_ROOT"
ALLOWED_DIRS_ENV = "OBSIDIAN_ALLOWED_DIRS"
DEFAULT_PLUGIN_ROOT = Path.home() / ".amadeus" / "mcp-tools" / "obsidian-second-brain"
MCP_SERVER_RELATIVE_PATH = Path("integrations") / "obsidian-mcp-server"
MAX_SEARCH_RESULTS = 20
READ_ONLY_SKILL_NOTE = (
    "Bu sunucu salt okunur: yazma adımlarını "
    "(save/capture/update/replace/move) uygulama; gerekiyorsa librarian ajanına devret."
)
VAULT_HEALTH_SCOPE_ERROR = (
    "vault sağlık taraması yalnız tüm vault erişimi olan ajanlarda kullanılabilir"
)
WRITE_ORIENTED_SKILL_PATTERN = re.compile(
    r"\b(?:save|saving|capture|capturing|update|updating|replace|replacing|"
    r"move|moving|write|writing|ingest|ingesting|graduate|graduating|"
    r"reconcile|reconciling)\b",
    re.IGNORECASE,
)

# FastMCP registers only this allowlist. Keep it explicit so tests can verify
# that write tools never enter this server's registry.
REGISTERED_TOOLS = (
    "obsidian_search",
    "obsidian_read_note",
    "obsidian_backlinks",
    "obsidian_vault_health",
    "obsidian_list_skills",
    "obsidian_get_skill",
)

_vault_ops_module: ModuleType | None = None


def parse_allowed_dirs(value: str | None) -> frozenset[str] | None:
    """Return configured top-level scopes, or None when the whole vault is allowed."""
    if value is None:
        return None
    scopes = frozenset(part.strip() for part in value.split(",") if part.strip())
    return scopes or None


def normalize_vault_path(
    path: str | Path,
    vault_root: str | Path | None = None,
) -> str | None:
    """Normalize a vault path to a relative POSIX path, or None if it escapes."""
    raw_path = os.fspath(path).strip()
    if not raw_path or "\\" in raw_path:
        return None

    if vault_root is not None:
        root = Path(vault_root).expanduser().resolve()
        candidate = Path(raw_path).expanduser()
        if not candidate.is_absolute():
            candidate = root / candidate
        resolved = candidate.resolve(strict=False)
        try:
            relative = resolved.relative_to(root)
        except ValueError:
            return None
        normalized = relative.as_posix()
        return "" if normalized == "." else normalized

    # In pure path tests, an absolute path is treated as rooted at the vault.
    if raw_path.startswith("/"):
        raw_path = raw_path.lstrip("/")
    parts: list[str] = []
    for part in raw_path.split("/"):
        if part in ("", "."):
            continue
        if part == "..":
            if not parts:
                return None
            parts.pop()
            continue
        parts.append(part)
    return "/".join(parts)


def is_path_allowed(
    path: str | Path | None,
    allowed_dirs: Collection[str] | None,
    vault_root: str | Path | None = None,
) -> bool:
    """Check a note path against the allowed top-level folder names."""
    if path is None:
        return False
    normalized = normalize_vault_path(path, vault_root)
    if normalized is None:
        return False
    if not allowed_dirs:
        return True
    if not normalized:
        return False
    top_level = normalized.split("/", 1)[0]
    return top_level in allowed_dirs


def _effective_limit(limit: int) -> int:
    return max(1, min(int(limit), MAX_SEARCH_RESULTS))


def filter_search_results(
    results: list[dict[str, Any]],
    allowed_dirs: Collection[str] | None,
    limit: int,
    vault_root: str | Path | None = None,
) -> list[dict[str, Any]]:
    """Keep allowed search hits in rank order and trim to the requested limit."""
    result_limit = _effective_limit(limit)
    if not allowed_dirs:
        return results[:result_limit]
    return [
        result
        for result in results
        if isinstance(result, dict)
        and is_path_allowed(result.get("path"), allowed_dirs, vault_root)
    ][:result_limit]


def _scoped_search(
    ops: ModuleType,
    query: str,
    allowed_dirs: Collection[str],
    limit: int,
) -> list[dict[str, Any]]:
    """Run the plugin's lexical ranking over scoped notes before applying limit.

    vault_ops.search has no candidate-scope argument and caps its results before
    this facade can filter them. The plugin's lexical helpers keep tokenization,
    cached note weights, and snippets aligned without changing its files.
    Semantic ranking is omitted here because its index currently ranks the whole
    vault and cannot be scoped through the plugin API.
    """
    vault = ops.resolve_vault()
    terms = ops._query_terms(query)
    if not terms:
        terms = ops._query_terms(query, drop_stopwords=False)
    if not terms:
        return []

    current_intent = bool(
        ops._CURRENT_INTENT & {term.lower() for term in re.split(r"\W+", query)}
    )
    scored: list[dict[str, Any]] = []
    scanned = 0
    truncated = False
    for md in ops._iter_notes(vault):
        if not is_path_allowed(md, allowed_dirs, vault):
            continue
        if scanned >= ops._MAX_FILES_SCANNED:
            truncated = True
            break
        scanned += 1
        entry = ops._scan_entry(md, vault)
        if entry is None:
            continue
        low, title_low, length_norm, static_weight, age_days, text = entry
        title_score = 0.0
        body_score = 0.0
        for term in terms:
            title_count = title_low.count(term)
            if title_count:
                title_score += 5.0 * (1.0 + math.log1p(title_count))
            body_count = low.count(term)
            if body_count:
                body_score += 1.0 + math.log1p(body_count)
        if ops._SEARCH_LENGTH_NORM:
            score = title_score + body_score / length_norm
        else:
            score = float(
                sum(low.count(term) + 5 * title_low.count(term) for term in terms)
            )
        if score:
            score *= static_weight
            score *= ops._freshness_weight(age_days, current_intent)
            scored.append(
                {
                    "path": md.relative_to(vault).as_posix(),
                    "title": md.stem,
                    "score": score,
                    "snippet": ops._snippet(text, terms),
                }
            )

    if truncated:
        print(
            f"warning: scoped search scanned only the newest {ops._MAX_FILES_SCANNED} notes; "
            "raise OBSIDIAN_SEARCH_MAX_FILES to cover the allowed folders",
            file=sys.stderr,
        )
    scored.sort(key=lambda result: result["score"], reverse=True)
    results = scored[:limit]
    for result in results:
        result.pop("score", None)
    if sys.version_info < (3, 10):
        # The plugin's freshness helper uses zip(strict=True), added in Python 3.10.
        return results
    return ops._freshness_rerank(results, vault, current_intent)


def filter_backlinks_result(
    result: dict[str, Any],
    allowed_dirs: Collection[str] | None,
    vault_root: str | Path | None = None,
) -> dict[str, Any]:
    """Filter backlink paths and report the number of visible backlinks."""
    if not allowed_dirs or not isinstance(result.get("backlinks"), list):
        return result
    filtered = [
        path
        for path in result["backlinks"]
        if is_path_allowed(path, allowed_dirs, vault_root)
    ]
    scoped_result = dict(result)
    scoped_result["backlinks"] = filtered
    scoped_result["count"] = len(filtered)
    return scoped_result


def _allowed_dirs() -> frozenset[str] | None:
    return parse_allowed_dirs(os.environ.get(ALLOWED_DIRS_ENV))


def _is_path_reference(target: str) -> bool:
    """Distinguish backlink paths from note titles and stems."""
    return "/" in target or "\\" in target or target in {".", ".."}


def _mark_write_oriented_skills(skills: Any) -> Any:
    """Mark structured skill entries whose metadata describes write actions."""
    if not isinstance(skills, list):
        return skills

    marked: list[Any] = []
    for skill in skills:
        if not isinstance(skill, dict):
            marked.append(skill)
            continue
        annotated = dict(skill)
        if WRITE_ORIENTED_SKILL_PATTERN.search(json.dumps(skill, ensure_ascii=False)):
            annotated["write_oriented"] = True
        marked.append(annotated)
    return marked


def _append_read_only_note(playbook: Any) -> Any:
    """Append the read-only boundary to textual skill instructions."""
    if isinstance(playbook, str):
        if READ_ONLY_SKILL_NOTE in playbook:
            return playbook
        return f"{playbook.rstrip()}\n\n{READ_ONLY_SKILL_NOTE}"

    if isinstance(playbook, list):
        if playbook and all(isinstance(item, dict) for item in playbook):
            return [_append_read_only_note(item) for item in playbook]
        if not playbook or not all(isinstance(item, str) for item in playbook):
            return playbook
        if playbook[-1] == READ_ONLY_SKILL_NOTE:
            return playbook
        return [*playbook, READ_ONLY_SKILL_NOTE]

    if isinstance(playbook, dict):
        if "error" in playbook:
            return playbook
        annotated = dict(playbook)
        for field in ("instructions", "content", "playbook", "body", "text", "markdown"):
            value = annotated.get(field)
            if isinstance(value, str):
                annotated[field] = _append_read_only_note(value)
                return annotated
        steps = annotated.get("steps")
        if isinstance(steps, list) and all(isinstance(step, str) for step in steps):
            annotated["steps"] = _append_read_only_note(steps)
            return annotated
        annotated["read_only_note"] = READ_ONLY_SKILL_NOTE
        return annotated

    return playbook


def _vault_ops() -> ModuleType:
    global _vault_ops_module
    if _vault_ops_module is not None:
        return _vault_ops_module

    configured_root = os.environ.get(PLUGIN_ROOT_ENV)
    plugin_root = Path(configured_root).expanduser() if configured_root else DEFAULT_PLUGIN_ROOT
    server_directory = plugin_root / MCP_SERVER_RELATIVE_PATH
    sys.path.insert(0, server_directory.as_posix())
    _vault_ops_module = importlib.import_module("vault_ops")
    return _vault_ops_module


def obsidian_search(query: str, limit: int = 6) -> str:
    """Search the Obsidian vault for relevant notes.

    Returns ranked matches with a snippet and the vault-relative path of each
    note (pass that path to obsidian_read_note to read the whole note).
    """
    ops = _vault_ops()
    allowed_dirs = _allowed_dirs()
    requested_limit = _effective_limit(limit)
    if allowed_dirs:
        root = ops.resolve_vault()
        results = _scoped_search(ops, query, allowed_dirs, requested_limit)
    else:
        root = None
        results = ops.search(query, limit=requested_limit)
    return json.dumps(
        {"results": filter_search_results(results, allowed_dirs, requested_limit, root)}
    )


def obsidian_read_note(path: str, offset: int = 0, limit: int = 20000) -> str:
    """Read a vault note by path with explicit pagination.

    If `truncated` is true, call again with the returned `next_offset` until it
    is null. This avoids silently losing the newest part of large dossiers.
    """
    ops = _vault_ops()
    allowed_dirs = _allowed_dirs()
    root = ops.resolve_vault()
    canonical_path = normalize_vault_path(path, root)
    if not canonical_path or (
        allowed_dirs and not is_path_allowed(canonical_path, allowed_dirs, root)
    ):
        return json.dumps({"error": "path is outside the allowed vault scopes"})
    return json.dumps(ops.read_note(canonical_path, offset=offset, limit=limit))


def obsidian_backlinks(target: str) -> str:
    """List every note that links to `target` via [[wikilink]].

    `target` is a note title/stem or vault-relative path. Use to review how a
    note is referenced or to navigate the knowledge graph.
    """
    ops = _vault_ops()
    allowed_dirs = _allowed_dirs()
    root = ops.resolve_vault() if allowed_dirs or _is_path_reference(target) else None
    if _is_path_reference(target):
        canonical_target = normalize_vault_path(target, root)
        if not canonical_target or (
            allowed_dirs and not is_path_allowed(canonical_target, allowed_dirs, root)
        ):
            return json.dumps({"error": "target is outside the allowed vault scopes"})
        target = canonical_target
    result = ops.backlinks(target)
    return json.dumps(filter_backlinks_result(result, allowed_dirs, root))


def obsidian_vault_health() -> str:
    """Run a bounded structural health check when the whole vault is allowed.

    Returns counts plus capped samples of orphan notes (no links in or out),
    wanted notes (a link exists but its target note does not yet - a wishlist,
    not an error), and notes with no frontmatter. Use to decide what to curate.
    """
    allowed_dirs = _allowed_dirs()
    if allowed_dirs:
        return json.dumps({"error": VAULT_HEALTH_SCOPE_ERROR})
    return json.dumps(_vault_ops().vault_health())


def obsidian_list_skills() -> str:
    """List the obsidian-second-brain skills (commands) available to run.

    Use this to discover higher-level behaviors beyond raw search/read -
    e.g. ingest a source, capture and graduate ideas, reconcile contradictions.
    Then call obsidian_get_skill(name) to get the steps.
    """
    skills = _mark_write_oriented_skills(_vault_ops().list_skills())
    return json.dumps({"skills": skills})


def obsidian_get_skill(name: str) -> str:
    """Get a skill's playbook (step-by-step instructions) by name.

    Returns instructions to follow with the read-only obsidian_* tools. Any
    write steps are marked with the server's read-only boundary. Example names:
    'obsidian-ingest', 'idea-discovery', 'obsidian-find', 'obsidian-save'.
    """
    playbook = _append_read_only_note(_vault_ops().get_skill(name))
    return json.dumps(playbook)


def main() -> None:
    from mcp.server.fastmcp import FastMCP

    server = FastMCP("obsidian-second-brain")
    _vault_ops()
    for name in REGISTERED_TOOLS:
        server.tool()(globals()[name])
    server.run()


if __name__ == "__main__":
    main()
