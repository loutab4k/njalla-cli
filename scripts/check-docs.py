#!/usr/bin/env python3
"""Check documentation and example plans without calling the provider API."""

import json
import re
import shutil
import subprocess
import tempfile
from pathlib import Path
from urllib.parse import unquote

ROOT = Path(__file__).resolve().parent.parent


def anchors(text):
    result = set()
    for heading in re.findall(r"^#{1,6} (.+)$", text, re.MULTILINE):
        heading = re.sub(r"[^\w\s-]", "", heading.lower())
        result.add(re.sub(r"\s", "-", heading))
    return result


def main():
    documents = [ROOT / "README.md", *sorted((ROOT / "docs").glob("*.md"))]
    inline_plans = []
    for path in documents:
        text = path.read_text()
        if len(re.findall(r"^# ", text, re.MULTILINE)) != 1:
            raise ValueError(f"{path.name}: expected one level-one heading")
        for target in re.findall(r"\[[^\]]+\]\(([^)]+)\)", text):
            if re.match(r"[a-z]+://", target):
                continue
            filename, _, fragment = unquote(target).partition("#")
            linked = (path.parent / filename).resolve() if filename else path
            if not linked.is_file():
                raise ValueError(f"{path.name}: missing link target {target}")
            if fragment and fragment not in anchors(linked.read_text()):
                raise ValueError(f"{path.name}: missing heading {target}")
        for language, snippet in re.findall(r"^```([^\n]*)\n(.*?)^```", text, re.MULTILINE | re.DOTALL):
            if language == "json":
                value = json.loads(snippet)
                if isinstance(value, dict) and "operations" in value:
                    inline_plans.append((path.name, value))
            elif language == "sh":
                subprocess.run(["sh", "-n"], input=snippet, text=True, check=True)
            elif language == "zsh":
                if shutil.which("zsh"):
                    subprocess.run(["zsh", "-n"], input=snippet, text=True, check=True)
                else:
                    print(f"SKIP zsh syntax: {path.name}, zsh is not installed")
    with tempfile.TemporaryDirectory(prefix="njalla-cli-docs-") as directory:
        binary = str(Path(directory) / "njalla-cli")
        subprocess.run(["go", "build", "-o", binary, "."], cwd=ROOT, check=True)
        plans = list(sorted((ROOT / "examples").glob("*.json")))
        for index, (_, plan) in enumerate(inline_plans):
            path = Path(directory) / f"inline-{index}.json"
            path.write_text(json.dumps(plan))
            plans.append(path)
        for path in plans:
            result = subprocess.run([binary, "validate", "-plan", str(path)], text=True, capture_output=True, check=True)
            output = json.loads(result.stdout)
            if output["status"] != "valid" or output["network_used"] is not False:
                raise ValueError(f"{path.name}: expected offline validation")
            print(f"PASS offline plan: {path.name}")
    print(f"PASS documentation: {len(documents)} files, local links, JSON, and shell syntax")


if __name__ == "__main__":
    main()
