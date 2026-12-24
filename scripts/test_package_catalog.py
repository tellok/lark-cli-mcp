import json
import unittest

from package_catalog import build_catalog


class CommandCatalogTest(unittest.TestCase):
    def setUp(self):
        self.source = {
            "schema_version": 1,
            "commands": [
                {"path": "api", "source": "builtin", "runnable": True},
                {"path": "docs", "source": "shortcut", "runnable": True},
                {"path": "docs +history-list", "source": "shortcut", "runnable": True, "risk": "read"},
                {"path": "calendar", "source": "service", "runnable": True},
                {"path": "calendar events", "source": "service", "runnable": True},
                {"path": "calendar events get", "source": "service", "runnable": True},
            ],
        }
        self.schema = {
            "name": "calendar events get",
            "inputSchema": {"type": "object"},
            "outputSchema": {"type": "object", "properties": {"event_id": {"type": "string"}}},
        }
        self.output = {
            ("--version",): "lark-cli version 1.0.100\n",
            ("help", "--help"): "Help for any command\n\nUsage:\n  lark-cli help [command] [flags]\n",
            ("__complete", ""): "api\ncalendar\ndocs\nhelp\n:4\n",
            ("__complete", "calendar", ""): "events\n:4\n",
            ("__complete", "calendar", "events", ""): "get\n:4\n",
            ("__complete", "docs", ""): "+history-list\tList document revisions\n:4\n",
            ("schema",): json.dumps([self.schema]),
        }

    def build(self):
        return build_catalog(self.source, "1.0.100", "a" * 40, lambda *argv: self.output[argv])

    def test_shortcuts_builtins_and_official_schema(self):
        entries = {entry["path"]: entry for entry in self.build()["commands"]}
        self.assertEqual(set(entries), {entry["path"] for entry in self.source["commands"]} | {"help"})
        self.assertEqual(entries["calendar events get"]["schema"], self.schema)
        self.assertNotIn("schema", entries["docs +history-list"])

    def test_command_missing_from_official_index_blocks_build(self):
        del self.source["commands"][2]
        self.source["commands"].insert(2, {"path": "docs +fetch", "source": "shortcut", "runnable": True})
        with self.assertRaisesRegex(ValueError, "unexpected.*history-list"):
            self.build()

    def test_command_missing_from_binary_blocks_build(self):
        self.output["__complete", "docs", ""] = ":4\n"
        with self.assertRaisesRegex(ValueError, "missing.*history-list"):
            self.build()

    def test_duplicate_command_blocks_build(self):
        self.source["commands"].append(self.source["commands"][2])
        with self.assertRaisesRegex(ValueError, "duplicate command docs"):
            self.build()

    def test_typed_command_missing_from_schema_blocks_build(self):
        self.output["schema",] = json.dumps([{**self.schema, "name": "calendar events list"}])
        with self.assertRaisesRegex(ValueError, "official CLI schema: missing.*calendar events get"):
            self.build()
