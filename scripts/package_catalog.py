"""Build a command catalog from the official source index and release binary."""

import argparse
from concurrent.futures import ThreadPoolExecutor
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile


def index_by_path(entries, key, label):
    if not isinstance(entries, list) or not entries:
        raise ValueError(f"{label}: expected a nonempty list")
    index = {}
    for entry in entries:
        path = entry.get(key) if isinstance(entry, dict) else None
        if not isinstance(path, str) or not path or path != " ".join(path.split()):
            raise ValueError(f"{label}: invalid command path {path!r}")
        if path in index:
            raise ValueError(f"{label}: duplicate command {path}")
        index[path] = entry
    return index


def check_paths(label, expected, observed):
    missing, unexpected = sorted(expected - observed), sorted(observed - expected)
    if missing or unexpected:
        raise ValueError(f"{label}: missing {missing}, unexpected {unexpected}")


def build_catalog(source, version, revision, run):
    if source.get("schema_version") != 1:
        raise ValueError("unsupported official command-index schema version")
    commands = index_by_path(source.get("commands"), "path", "official command index")
    if run("--version").strip() != f"lark-cli version {version}":
        raise ValueError(f"installed CLI does not report version {version}")

    # Cobra attaches a help command when the released binary executes its root.
    # The upstream source exporter walks the root before that happens.
    if "help" not in commands:
        help_text = run("help", "--help")
        if "lark-cli help [command]" not in help_text:
            raise ValueError("the released CLI did not report help usage")
        commands["help"] = {
            "path": "help", "use": "help [command]", "source": "builtin",
            "short": help_text.splitlines()[0], "runnable": True, "help": help_text,
        }

    parents = {path.rpartition(" ")[0] for path in commands}
    hidden = {path for path, entry in commands.items() if entry.get("hidden")}
    children = {parent: set() for parent in parents - hidden}
    for path, entry in commands.items():
        parent, _, name = path.rpartition(" ")
        if path not in hidden and parent in children and (entry["runnable"] or path in parents):
            children[parent].add(name)

    def verify_children(parent):
        lines = run("__complete", *parent.split(), "").splitlines()
        if not lines or not re.fullmatch(r":[0-9]+", lines[-1]):
            raise ValueError(f"{parent or 'root'}: CLI did not return a completion directive")
        names = {line.split("\t", 1)[0] for line in lines[:-1] if line}
        check_paths(f"CLI completion for {parent or 'root'}", children[parent], names)

    with ThreadPoolExecutor(max_workers=4) as pool:
        for _ in pool.map(verify_children, sorted(children)):
            pass

    schemas = index_by_path(json.loads(run("schema")), "name", "official CLI schema")
    # Generated service groups are runnable in the upstream index because
    # they can show help. Their leaf commands are the typed API methods.
    expected_schemas = {
        path for path, entry in commands.items()
        if entry["source"] == "service" and entry["runnable"]
        and path not in parents and path not in hidden
    }
    check_paths("official CLI schema", expected_schemas, schemas.keys())
    for path, schema in schemas.items():
        if not all(isinstance(schema.get(key), dict) for key in ("inputSchema", "outputSchema")):
            raise ValueError(f"official CLI schema is incomplete for {path}")
        commands[path]["schema"] = schema

    paths = sorted(commands)
    return {
        "version": version,
        "revision": revision,
        "paths_sha256": hashlib.sha256("".join(path + "\n" for path in paths).encode()).hexdigest(),
        "commands": [commands[path] for path in paths],
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--index", required=True, type=Path)
    parser.add_argument("--binary", required=True, type=Path)
    parser.add_argument("--version", required=True)
    parser.add_argument("--revision", required=True)
    parser.add_argument("--output", required=True, type=Path)
    args = parser.parse_args()
    if not re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", args.version) or not re.fullmatch(r"[0-9a-f]{40}", args.revision):
        parser.error("expected an exact CLI version and full upstream Git commit")
    binary = args.binary.resolve()
    with tempfile.TemporaryDirectory(prefix="lark-catalog-") as work:
        env = {
            "PATH": os.environ["PATH"],
            "HOME": work,
            "LC_ALL": "C",
            "LARKSUITE_CLI_CONFIG_DIR": work + "/config",
            "LARKSUITE_CLI_DATA_DIR": work + "/data",
            "LARKSUITE_CLI_BRAND": "feishu",
            "LARKSUITE_CLI_NO_UPDATE_NOTIFIER": "1",
            "LARKSUITE_CLI_NO_SKILLS_NOTIFIER": "1",
        }

        def run(*argv):
            return subprocess.run(
                [binary, *argv], cwd=work, env=env, check=True,
                capture_output=True, text=True, encoding="utf-8", timeout=45,
            ).stdout

        source = json.loads(args.index.read_text(encoding="utf-8"))
        catalog = build_catalog(source, args.version, args.revision, run)
    args.output.write_text(
        json.dumps(catalog, sort_keys=True, separators=(",", ":"), ensure_ascii=False, allow_nan=False) + "\n",
        encoding="utf-8",
    )
    print(f"Cataloged {len(catalog['commands'])} official CLI {args.version} command paths")


if __name__ == "__main__":
    main()
