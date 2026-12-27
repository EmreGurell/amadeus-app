import importlib.util
import json
import os
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch


SCRIPT_PATH = Path(__file__).with_name("obsidian-read-mcp.py")
SPEC = importlib.util.spec_from_file_location("obsidian_read_mcp", SCRIPT_PATH)
MODULE = importlib.util.module_from_spec(SPEC)
assert SPEC is not None and SPEC.loader is not None
SPEC.loader.exec_module(MODULE)


class ScopeFilteringTests(unittest.TestCase):
    def test_empty_scope_list_allows_the_whole_vault(self):
        self.assertIsNone(MODULE.parse_allowed_dirs(" ,  "))
        self.assertTrue(MODULE.is_path_allowed("Knowledge/note.md", None))

    def test_search_filters_before_trimming_and_keeps_rank_order(self):
        scopes = MODULE.parse_allowed_dirs("Projects, Daily")
        results = [
            {"path": "Knowledge/a.md"},
            {"path": "Projects/b.md"},
            {"path": "Daily/c.md"},
            {"path": "projects/d.md"},
            {"path": "Projects/e.md"},
        ]

        self.assertEqual(
            MODULE.filter_search_results(results, scopes, 2),
            [{"path": "Projects/b.md"}, {"path": "Daily/c.md"}],
        )

    def test_unscoped_search_keeps_using_plugin_search(self):
        class FakeVaultOps:
            requested_limit = None

            def search(self, query, *, limit):
                self.requested_limit = limit
                return [{"path": "Knowledge/a.md"}]

        fake_ops = FakeVaultOps()
        with patch.object(MODULE, "_vault_ops_module", fake_ops), patch.dict(os.environ):
            os.environ.pop(MODULE.ALLOWED_DIRS_ENV, None)
            response = json.loads(MODULE.obsidian_search("topic", limit=1))

        self.assertEqual(fake_ops.requested_limit, 1)
        self.assertEqual(response["results"], [{"path": "Knowledge/a.md"}])


class ScopedSearchTests(unittest.TestCase):
    def test_scoped_search_ranks_inside_scope_before_limit(self):
        ops = MODULE._vault_ops()
        with tempfile.TemporaryDirectory() as temporary_directory:
            vault_root = Path(temporary_directory) / "vault"
            projects = vault_root / "Projects"
            knowledge = vault_root / "Knowledge"
            projects.mkdir(parents=True)
            knowledge.mkdir()
            target = projects / "Amadeus.md"
            target.write_text("Amadeus target note\n", encoding="utf-8")
            for index in range(MODULE.MAX_SEARCH_RESULTS):
                note = knowledge / f"Amadeus archive {index:02d}.md"
                note.write_text("Amadeus " * 100, encoding="utf-8")

            with patch.dict(
                os.environ,
                {
                    "OBSIDIAN_VAULT_PATH": str(vault_root),
                    MODULE.ALLOWED_DIRS_ENV: "Projects",
                },
            ), patch.object(MODULE, "_vault_ops_module", ops):
                # Python 3.9 cannot run the plugin's zip(strict=True) helper;
                # the test only needs its lexical ranking to establish the fixture.
                with patch.object(
                    ops, "_freshness_rerank", lambda results, vault, intent: results
                ):
                    unscoped_top_hits = ops.search(
                        "Amadeus", limit=MODULE.MAX_SEARCH_RESULTS, semantic=False
                    )
                self.assertNotIn(
                    "Projects/Amadeus.md",
                    [hit["path"] for hit in unscoped_top_hits],
                )

                response = json.loads(MODULE.obsidian_search("Amadeus"))

        self.assertEqual(
            [hit["path"] for hit in response["results"]],
            ["Projects/Amadeus.md"],
        )

    def test_backlinks_filter_paths_and_count(self):
        result = {
            "target": "note",
            "count": 3,
            "backlinks": ["Daily/a.md", "Projects/b.md", "Knowledge/c.md"],
        }

        self.assertEqual(
            MODULE.filter_backlinks_result(result, frozenset({"Daily", "Projects"})),
            {
                "target": "note",
                "count": 2,
                "backlinks": ["Daily/a.md", "Projects/b.md"],
            },
        )

    def test_scoped_health_returns_error_without_running_vault_scan(self):
        class FakeVaultOps:
            health_called = False

            def vault_health(self):
                self.health_called = True
                return {
                    "orphans": {"count": 2, "sample": ["Daily/a.md", "Knowledge/b.md"]},
                    "wanted_notes": {"count": 1, "sample": []},
                    "missing_frontmatter": {"count": 1, "sample": []},
                }

        fake_ops = FakeVaultOps()
        with patch.object(MODULE, "_vault_ops_module", fake_ops), patch.dict(
            os.environ, {MODULE.ALLOWED_DIRS_ENV: "Daily"}
        ):
            response = json.loads(MODULE.obsidian_vault_health())

        self.assertEqual(
            response,
            {
                "error": "vault sağlık taraması yalnız tüm vault erişimi olan ajanlarda kullanılabilir"
            },
        )
        self.assertFalse(fake_ops.health_called)

    def test_unscoped_health_returns_plugin_result_unchanged(self):
        result = {
            "orphans": {"count": 2, "sample": ["Daily/a.md", "Knowledge/b.md"]},
            "wanted_notes": {
                "count": 1,
                "sample": [{"in": "Projects/source.md", "link": "wanted"}],
            },
            "missing_frontmatter": {"count": 2, "sample": ["Daily/c.md", "Knowledge/d.md"]},
        }

        class FakeVaultOps:
            health_called = False

            def vault_health(self):
                self.health_called = True
                return result

        fake_ops = FakeVaultOps()
        with patch.object(MODULE, "_vault_ops_module", fake_ops), patch.dict(os.environ):
            os.environ.pop(MODULE.ALLOWED_DIRS_ENV, None)
            response = json.loads(MODULE.obsidian_vault_health())

        self.assertEqual(response, result)
        self.assertTrue(fake_ops.health_called)


class PathNormalizationTests(unittest.TestCase):
    def test_normalizes_dot_and_parent_segments(self):
        self.assertEqual(
            MODULE.normalize_vault_path("./Projects/notes/../readme.md"),
            "Projects/readme.md",
        )
        self.assertIsNone(MODULE.normalize_vault_path("../../Projects/readme.md"))
        self.assertIsNone(MODULE.normalize_vault_path(r"Projects\secret.md"))

    def test_backslash_backlink_paths_do_not_pass_scope_filter(self):
        result = {
            "target": "note",
            "count": 1,
            "backlinks": [r"Projects\secret.md"],
        }

        self.assertEqual(
            MODULE.filter_backlinks_result(result, frozenset({"Projects"})),
            {"target": "note", "count": 0, "backlinks": []},
        )

    def test_absolute_paths_are_resolved_from_the_vault_root(self):
        with tempfile.TemporaryDirectory() as temporary_directory:
            vault_root = Path(temporary_directory) / "vault"
            note = vault_root / "Projects" / "note.md"
            note.parent.mkdir(parents=True)
            note.touch()

            self.assertEqual(
                MODULE.normalize_vault_path(note, vault_root),
                "Projects/note.md",
            )
            self.assertTrue(
                MODULE.is_path_allowed(note, frozenset({"Projects"}), vault_root)
            )
            self.assertFalse(
                MODULE.is_path_allowed(note, frozenset({"projects"}), vault_root)
            )
            self.assertIsNone(
                MODULE.normalize_vault_path(Path(temporary_directory) / "outside.md", vault_root)
            )

    def test_resolves_symlinks_before_scope_check(self):
        with tempfile.TemporaryDirectory() as temporary_directory:
            vault_root = Path(temporary_directory) / "vault"
            allowed_dir = vault_root / "Projects"
            hidden_dir = vault_root / "Knowledge"
            allowed_dir.mkdir(parents=True)
            hidden_dir.mkdir()
            (hidden_dir / "note.md").touch()
            (allowed_dir / "shortcut").symlink_to(hidden_dir, target_is_directory=True)

            self.assertFalse(
                MODULE.is_path_allowed(
                    "Projects/shortcut/note.md",
                    frozenset({"Projects"}),
                    vault_root,
                )
            )

    def test_read_tool_rejects_disallowed_path_with_clear_error(self):
        class FakeVaultOps:
            read_called = False

            @staticmethod
            def resolve_vault():
                return "/vault"

            def read_note(self, path, *, offset, limit):
                self.read_called = True
                return {"path": path}

        fake_ops = FakeVaultOps()
        with patch.object(MODULE, "_vault_ops_module", fake_ops), patch.dict(
            os.environ, {MODULE.ALLOWED_DIRS_ENV: "Projects"}
        ):
            response = json.loads(MODULE.obsidian_read_note("Knowledge/secret.md"))

        self.assertEqual(response, {"error": "path is outside the allowed vault scopes"})
        self.assertFalse(fake_ops.read_called)

    def test_read_tool_rejects_backslash_aliases(self):
        class FakeVaultOps:
            read_called = False

            @staticmethod
            def resolve_vault():
                return "/vault"

            def read_note(self, path, *, offset, limit):
                self.read_called = True
                return {"path": path}

        fake_ops = FakeVaultOps()
        with patch.object(MODULE, "_vault_ops_module", fake_ops), patch.dict(
            os.environ, {MODULE.ALLOWED_DIRS_ENV: "Projects"}
        ):
            response = json.loads(MODULE.obsidian_read_note(r"Projects\secret.md"))

        self.assertEqual(response, {"error": "path is outside the allowed vault scopes"})
        self.assertFalse(fake_ops.read_called)

    def test_read_tool_reads_the_same_canonical_path_it_checks(self):
        class FakeVaultOps:
            read_path = None

            def __init__(self, root):
                self.root = root

            def resolve_vault(self):
                return self.root

            def read_note(self, path, *, offset, limit):
                self.read_path = path
                return {"path": path}

        with tempfile.TemporaryDirectory() as temporary_directory:
            vault_root = Path(temporary_directory) / "vault"
            (vault_root / "Projects").mkdir(parents=True)
            fake_ops = FakeVaultOps(vault_root)
            with patch.object(MODULE, "_vault_ops_module", fake_ops), patch.dict(
                os.environ, {MODULE.ALLOWED_DIRS_ENV: "Projects"}
            ):
                response = json.loads(
                    MODULE.obsidian_read_note("./Projects/notes/../note.md")
                )

        self.assertEqual(fake_ops.read_path, "Projects/note.md")
        self.assertEqual(response, {"path": "Projects/note.md"})

    def test_backlinks_canonicalize_path_targets_before_calling_plugin(self):
        class FakeVaultOps:
            target = None

            def __init__(self, root):
                self.root = root

            def resolve_vault(self):
                return self.root

            def backlinks(self, target):
                self.target = target
                return {"target": target, "count": 0, "backlinks": []}

        with tempfile.TemporaryDirectory() as temporary_directory:
            vault_root = Path(temporary_directory) / "vault"
            vault_root.mkdir()
            fake_ops = FakeVaultOps(vault_root)
            with patch.object(MODULE, "_vault_ops_module", fake_ops), patch.dict(
                os.environ, {MODULE.ALLOWED_DIRS_ENV: "Projects"}
            ):
                response = json.loads(
                    MODULE.obsidian_backlinks("./Projects/notes/../note.md")
                )

        self.assertEqual(fake_ops.target, "Projects/note.md")
        self.assertEqual(response["target"], "Projects/note.md")

    def test_backlinks_reject_backslash_path_targets(self):
        class FakeVaultOps:
            backlinks_called = False

            @staticmethod
            def resolve_vault():
                return "/vault"

            def backlinks(self, target):
                self.backlinks_called = True
                return {"target": target, "count": 0, "backlinks": []}

        fake_ops = FakeVaultOps()
        with patch.object(MODULE, "_vault_ops_module", fake_ops), patch.dict(
            os.environ, {MODULE.ALLOWED_DIRS_ENV: "Projects"}
        ):
            response = json.loads(MODULE.obsidian_backlinks(r"Projects\secret.md"))

        self.assertEqual(
            response, {"error": "target is outside the allowed vault scopes"}
        )
        self.assertFalse(fake_ops.backlinks_called)


class RegistryTests(unittest.TestCase):
    def test_registry_contains_only_read_tools(self):
        write_tools = {
            "obsidian_save_note",
            "obsidian_capture",
            "obsidian_update_note",
            "obsidian_replace_text",
            "obsidian_move_note",
            "obsidian_validate_note",
        }
        self.assertEqual(
            MODULE.REGISTERED_TOOLS,
            (
                "obsidian_search",
                "obsidian_read_note",
                "obsidian_backlinks",
                "obsidian_vault_health",
                "obsidian_list_skills",
                "obsidian_get_skill",
            ),
        )
        self.assertTrue(write_tools.isdisjoint(MODULE.REGISTERED_TOOLS))


class SkillOutputTests(unittest.TestCase):
    def test_list_skills_marks_write_oriented_structured_entries(self):
        class FakeVaultOps:
            @staticmethod
            def list_skills():
                return [
                    {"name": "obsidian-save", "description": "Save a note"},
                    {"name": "obsidian-find", "description": "Find related notes"},
                ]

        with patch.object(MODULE, "_vault_ops_module", FakeVaultOps()):
            response = json.loads(MODULE.obsidian_list_skills())

        self.assertTrue(response["skills"][0]["write_oriented"])
        self.assertNotIn("write_oriented", response["skills"][1])

    def test_get_skill_appends_read_only_note_to_playbook_text(self):
        class FakeVaultOps:
            @staticmethod
            def get_skill(name):
                return {"name": name, "content": "Step 1: inspect the note."}

        with patch.object(MODULE, "_vault_ops_module", FakeVaultOps()):
            response = json.loads(MODULE.obsidian_get_skill("example"))

        self.assertIn("Step 1: inspect the note.", response["content"])
        self.assertTrue(response["content"].endswith(MODULE.READ_ONLY_SKILL_NOTE))

    def test_get_skill_appends_read_only_note_to_string_playbooks(self):
        class FakeVaultOps:
            @staticmethod
            def get_skill(name):
                return "Step 1: inspect the note."

        with patch.object(MODULE, "_vault_ops_module", FakeVaultOps()):
            response = json.loads(MODULE.obsidian_get_skill("example"))

        self.assertTrue(response.endswith(MODULE.READ_ONLY_SKILL_NOTE))


if __name__ == "__main__":
    unittest.main()
