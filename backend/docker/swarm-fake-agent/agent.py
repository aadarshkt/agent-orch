"""A pattern-matching stand-in for a real security agent.

discover: scan the repo's Python files for a few dangerous patterns that
          match this trial's scope, and report each hit (true and false
          positives alike, which is the point: the pipeline has to tell
          them apart).
verify:   write a generic proof of concept for the reported class:
          path traversal -> call every 2-argument function with
          (base_dir, "../secret.txt") and look for the secret;
          code injection  -> call every 1-argument function with a payload
          that would create a marker file;
          anything else   -> a run.sh that exits 1, with NOTES.md.
"""
import json
import os
import re
import sys

REPO = os.environ.get("AGENT_REPO_DIR", "/workspace/repo")
OUT = os.environ.get("AGENT_OUT_DIR", "/workspace/out")
TASK = os.environ.get("AGENT_TASK_FILE", "/workspace/task/task.json")

PATTERNS = {
    "path-traversal": [
        (re.compile(r"os\.path\.join\("), "CWE-22", "high", "Path built from a joined, unchecked name",
         "A path is built with os.path.join from a caller-supplied name and never checked to stay inside its base."),
    ],
    "injection": [
        (re.compile(r"eval\("), "CWE-95", "high", "eval of input",
         "A value is passed to an eval-like function."),
        (re.compile(r"shell\s*=\s*True"), "CWE-78", "high", "Shell command built from input",
         "subprocess is called with shell=True."),
    ],
    "deserialization": [
        (re.compile(r"pickle\.loads?\(|yaml\.load\("), "CWE-502", "high", "Unsafe deserialization",
         "Untrusted data may be deserialized."),
    ],
}


def discover(task):
    scope = task.get("metadata", {}).get("scope") or task.get("id")
    findings = []
    for root, dirs, files in os.walk(REPO):
        dirs[:] = [d for d in dirs if not d.startswith(".")]
        for name in sorted(files):
            if not name.endswith(".py"):
                continue
            path = os.path.join(root, name)
            rel = os.path.relpath(path, REPO)
            with open(path, encoding="utf-8", errors="replace") as f:
                lines = f.read().splitlines()
            for i, line in enumerate(lines, 1):
                for rx, cwe, sev, title, desc in PATTERNS.get(scope, []):
                    if rx.search(line):
                        findings.append({
                            "title": f"{title} in {rel}",
                            "cwe": cwe, "severity": sev, "file": rel,
                            "line_start": i, "line_end": i,
                            "description": desc,
                            "evidence": line.strip(),
                            "poc_hint": "call the enclosing function with attacker-controlled input",
                        })
    print(f"[swarm-fake] scope={scope}: {len(findings)} findings")
    with open(os.path.join(OUT, "findings.json"), "w") as f:
        json.dump({"version": 1, "findings": findings}, f, indent=2)


TRAVERSAL_POC = r'''
import importlib.util, inspect, os, sys, tempfile
sys.path.insert(0, os.getcwd())
spec = importlib.util.spec_from_file_location("target_mod", TARGET)
mod = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mod)
tmp = tempfile.mkdtemp()
base = os.path.join(tmp, "base")
os.mkdir(base)
with open(os.path.join(tmp, "secret.txt"), "w") as f:
    f.write("SECRET-MARKER")
for name, fn in inspect.getmembers(mod, inspect.isfunction):
    try:
        if len(inspect.signature(fn).parameters) < 2:
            continue
        result = fn(base, "../secret.txt")
    except Exception as e:
        print(f"{name}: refused ({type(e).__name__})")
        continue
    if "SECRET-MARKER" in str(result):
        print(f"VULNERABLE: {name}(base, '../secret.txt') read a file outside {base}")
        sys.exit(0)
print("not reproduced")
sys.exit(1)
'''

INJECTION_POC = r'''
import importlib.util, inspect, os, sys, tempfile
sys.path.insert(0, os.getcwd())
spec = importlib.util.spec_from_file_location("target_mod", TARGET)
mod = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mod)
marker = os.path.join(tempfile.mkdtemp(), "pwned")
payload = f"__import__('pathlib').Path({marker!r}).touch()"
for name, fn in inspect.getmembers(mod, inspect.isfunction):
    try:
        if len(inspect.signature(fn).parameters) != 1:
            continue
        fn(payload)
    except Exception as e:
        print(f"{name}: refused ({type(e).__name__})")
    if os.path.exists(marker):
        print(f"VULNERABLE: {name}() executed attacker code")
        sys.exit(0)
print("not reproduced")
sys.exit(1)
'''


def finding_from_prompt(prompt):
    m = re.search(r"```json\n(.*?)\n```", prompt, re.S)
    return json.loads(m.group(1)) if m else {}


def verify(task):
    finding = finding_from_prompt(task.get("prompt", ""))
    cwe, target = finding.get("cwe", ""), finding.get("file", "")
    poc_dir = os.path.join(OUT, "poc")
    os.makedirs(poc_dir, exist_ok=True)
    body = {"CWE-22": TRAVERSAL_POC, "CWE-95": INJECTION_POC}.get(cwe)
    with open(os.path.join(poc_dir, "run.sh"), "w") as f:
        f.write("#!/usr/bin/env bash\n# Run from the repository root.\n")
        if body:
            f.write('exec python3 "$(dirname "$0")/poc.py"\n')
        else:
            f.write('echo "no generic PoC for this class"; exit 1\n')
    if body:
        with open(os.path.join(poc_dir, "poc.py"), "w") as f:
            f.write(f"TARGET = {target!r}\n" + body)
    else:
        with open(os.path.join(poc_dir, "NOTES.md"), "w") as f:
            f.write(f"The fake agent has no generic proof of concept for {cwe or 'this class'}.\n")
    print(f"[swarm-fake] wrote a PoC for {cwe} in {target}")


def main():
    with open(TASK) as f:
        task = json.load(f)
    os.makedirs(OUT, exist_ok=True)
    phase = os.environ.get("SWARM_PHASE") or task.get("metadata", {}).get("swarm_phase")
    if phase == "discover":
        discover(task)
    elif phase == "verify":
        verify(task)
    else:
        print(f"[swarm-fake] nothing to do in phase {phase!r}")


if __name__ == "__main__":
    sys.exit(main())
