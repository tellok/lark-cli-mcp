"""Bundle the official skill files from the verified Lark CLI release commit."""

import argparse
import base64
import json
from pathlib import Path, PurePosixPath
import re
import subprocess
import tempfile

import yaml

UPSTREAM = "https://github.com/larksuite/cli.git"
VERSION_RE = re.compile(r"[0-9]+\.[0-9]+\.[0-9]+")
REVISION_RE = re.compile(r"[0-9a-f]{40}")
SKILL_NAME_RE = re.compile(r"lark-[a-z0-9-]+")
FILE_NAME_RE = re.compile(r"[A-Za-z0-9_][A-Za-z0-9_.-]*")


def git(repo, *args):
    return subprocess.check_output(["git", "-C", str(repo), *args])


def bundle(repo, version, revision, license_path):
    tag = f"refs/tags/v{version}"
    actual_revision = git(repo, "rev-parse", "--verify", f"{tag}^{{commit}}").decode().strip()
    if actual_revision != revision:
        raise ValueError("upstream release tag does not identify the resolved commit")
    package = json.loads(git(repo, "show", f"{revision}:package.json"))
    if (package["name"], package["version"], package["license"]) != ("@larksuite/cli", version, "MIT"):
        raise ValueError("unexpected CLI package name, version or license")
    if git(repo, "show", f"{revision}:LICENSE") != license_path.read_bytes():
        raise ValueError("upstream license differs from UPSTREAM-LICENSE")

    skills = {}
    for entry in git(repo, "ls-tree", "-r", "-z", revision, "--", "skills").split(b"\0"):
        if not entry:
            continue
        metadata, path = entry.decode().split("\t", 1)
        mode, kind, blob_id = metadata.split()
        pieces = PurePosixPath(path).parts
        if (
            mode not in ("100644", "100755")
            or kind != "blob"
            or len(pieces) < 3
            or not SKILL_NAME_RE.fullmatch(pieces[1])
            or not all(FILE_NAME_RE.fullmatch(part) for part in pieces[2:])
        ):
            raise ValueError(f"unexpected skill file: {path}")
        name, relative = pieces[1], "/".join(pieces[2:])
        raw = git(repo, "cat-file", "blob", blob_id)
        skill = skills.setdefault(name, {"name": name, "files": {}})
        skill["files"][relative] = base64.b64encode(raw).decode("ascii")
        if relative == "SKILL.md":
            header, separator, _ = raw.decode("utf-8").partition("\n---\n")
            if not separator or not header.startswith("---\n"):
                raise ValueError(f"invalid skill frontmatter: {path}")
            frontmatter = yaml.safe_load(header[4:])
            if (
                not isinstance(frontmatter, dict)
                or frontmatter.get("name") != name
                or not isinstance(frontmatter.get("description"), str)
                or not frontmatter["description"].strip()
            ):
                raise ValueError(f"invalid skill name or description: {path}")
            skill["frontmatter"] = frontmatter
    if not {"lark-shared", "lark-doc"}.issubset(skills) or any("frontmatter" not in entry for entry in skills.values()):
        raise ValueError("upstream release has an incomplete skill collection")
    return {"version": version, "revision": revision, "skills": [skills[name] for name in sorted(skills)]}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--version", required=True)
    parser.add_argument("--revision", required=True)
    parser.add_argument("--license", required=True, type=Path)
    parser.add_argument("--output", required=True, type=Path)
    parser.add_argument("--repo", type=Path, help="use a local copy of the upstream release for verification")
    args = parser.parse_args()
    if not VERSION_RE.fullmatch(args.version) or not REVISION_RE.fullmatch(args.revision):
        parser.error("expected an exact stable version and full Git commit ID")

    with tempfile.TemporaryDirectory() as tmp:
        repo = args.repo
        if repo is None:
            repo = Path(tmp)
            tag = f"refs/tags/v{args.version}"
            git(repo, "init", "--quiet")
            git(repo, "fetch", "--quiet", "--depth", "1", UPSTREAM, f"{tag}:{tag}")
        data = bundle(repo, args.version, args.revision, args.license)
        args.output.write_text(
            json.dumps(data, sort_keys=True, separators=(",", ":"), ensure_ascii=False, allow_nan=False) + "\n",
            encoding="utf-8",
        )
    files = sum(len(entry["files"]) for entry in data["skills"])
    print(f"Bundled {len(data['skills'])} skills and {files} files from Lark CLI {args.version} ({args.revision})")


if __name__ == "__main__":
    main()
