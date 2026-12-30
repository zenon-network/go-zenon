#!/usr/bin/env python3
"""Standalone mutant self-verification runner for `ledger`.

Loads the active `ledger` mutant specs directly from the central
registry (`test/bend/mutants.py`) so standalone execution stays strictly
in sync with `test/bend/run.sh`.
"""

import argparse
import os
import shutil
import subprocess
import sys
import tempfile
from typing import List, Optional, Tuple

_BEND_DIR = os.path.abspath(os.path.join(os.path.dirname(os.path.abspath(__file__)), ".."))
if _BEND_DIR not in sys.path:
    sys.path.insert(0, _BEND_DIR)

from mutants import MUTANTS, Mutant  # noqa: E402

LEDGER_MUTANTS: List[Mutant] = list(MUTANTS["ledger"])


def resolve_bend_bin(explicit: Optional[str] = None) -> str:
    if explicit and os.path.isfile(explicit) and os.access(explicit, os.X_OK):
        return explicit
    env_bin = os.environ.get("BEND_BIN", "")
    if env_bin and os.path.isfile(env_bin) and os.access(env_bin, os.X_OK):
        return env_bin
    home_bin = os.path.expanduser("~/.bend/bin/bend")
    if os.path.isfile(home_bin) and os.access(home_bin, os.X_OK):
        return home_bin
    found = shutil.which("bend")
    if found:
        return found
    raise FileNotFoundError("bend binary not found (checked BEND_BIN, ~/.bend/bin/bend, PATH)")


def last_nonempty_line(text: str) -> str:
    lines = [ln.strip() for ln in text.splitlines() if ln.strip()]
    return lines[-1] if lines else ""


def extract_failure_location(text: str) -> str:
    for ln in text.splitlines():
        s = ln.strip()
        if s.startswith("Location:"):
            return s
    return ""


def run_bend(bend_bin: str, workdir: str, args: List[str]) -> Tuple[int, str]:
    env = dict(os.environ)
    env["BEND_NO_TELEMETRY"] = "1"
    proc = subprocess.run(
        [bend_bin] + args,
        cwd=workdir,
        env=env,
        capture_output=True,
        text=True,
    )
    out = (proc.stdout or "") + ("\n" + proc.stderr if proc.stderr else "")
    return proc.returncode, out


def verify_all_mutants(repo_root: str, bend_bin: str) -> int:
    suite = "ledger"
    src_bend = os.path.join(repo_root, "test", "bend")
    src_common = os.path.join(src_bend, "common")
    src_suite = os.path.join(src_bend, suite)

    ver_rc, ver_out = run_bend(bend_bin, repo_root, ["version"])
    print(f"=== {suite} mutant self-verification ({last_nonempty_line(ver_out)}, n={len(LEDGER_MUTANTS)}) ===")
    if ver_rc != 0:
        print(f"ERROR: bend version failed: {ver_out}", file=sys.stderr)
        return 2

    base_p_rc, base_p_out = run_bend(bend_bin, repo_root, [f"test/bend/{suite}/PROOF.bend", "--check-only"])
    if base_p_rc != 0 or "ALL PROOFS CHECK" not in base_p_out:
        print(f"  [ERROR]  baseline PROOF.bend failed (rc={base_p_rc}):\n{base_p_out}", file=sys.stderr)
        return 2
    print(f"  [ok]     {suite} baseline PROOF.bend: ALL PROOFS CHECK")

    base_w_rc, base_w_out = run_bend(bend_bin, repo_root, [f"test/bend/{suite}/witness.bend"])
    base_val = last_nonempty_line(base_w_out)
    if base_w_rc != 0 or base_val not in ("True{}", "True"):
        print(f"  [ERROR]  baseline witness.bend failed (rc={base_w_rc}, out={base_val!r})", file=sys.stderr)
        return 2
    print(f"  [ok]     {suite} baseline witness.bend: {base_val}")

    caught = 0
    total = len(LEDGER_MUTANTS)

    for m in LEDGER_MUTANTS:
        tmp_dir = tempfile.mkdtemp(prefix=f"go-zenon-ledger-{m.name}-")
        try:
            dest_bend = os.path.join(tmp_dir, "test", "bend")
            os.makedirs(dest_bend, exist_ok=True)
            shutil.copytree(src_common, os.path.join(dest_bend, "common"))
            shutil.copytree(src_suite, os.path.join(dest_bend, suite))

            target = os.path.join(dest_bend, suite, m.rel_path)
            with open(target, "r", encoding="utf-8") as fh:
                orig = fh.read()
            count = orig.count(m.old)
            if count != 1:
                print(f"  [ERROR]  {suite}/{m.name}: expected 1 match in {m.rel_path}, found {count}", file=sys.stderr)
                continue
            mutated = orig.replace(m.old, m.new, 1)
            with open(target, "w", encoding="utf-8") as fh:
                fh.write(mutated)

            m_rc, m_out = run_bend(bend_bin, tmp_dir, [f"test/bend/{suite}/model.bend", "--check-only"])
            if m_rc != 0 or "ALL PROOFS CHECK" not in m_out:
                print(f"  [ERROR]  {suite}/{m.name}: mutated model.bend failed typecheck (rc={m_rc}):\n{m_out}", file=sys.stderr)
                continue

            p_rc, p_out = run_bend(bend_bin, tmp_dir, [f"test/bend/{suite}/PROOF.bend", "--check-only"])
            w_rc, w_out = run_bend(bend_bin, tmp_dir, [f"test/bend/{suite}/witness.bend"])

            proof_passed = (p_rc == 0) or ("ALL PROOFS CHECK" in p_out)
            proof_has_fail = "SOME PROOFS FAIL" in p_out
            wit_val = last_nonempty_line(w_out)
            wit_flipped = (w_rc == 0) and (wit_val in ("False{}", "False"))
            loc = extract_failure_location(p_out)

            if proof_passed:
                print(f"  [MISSED] {suite}/{m.name}: PROOF STILL PASSED (witness={wit_val!r})", file=sys.stderr)
            elif not proof_has_fail:
                print(f"  [ERROR]  {suite}/{m.name}: PROOF failed without SOME PROOFS FAIL (rc={p_rc})", file=sys.stderr)
            elif not wit_flipped:
                print(f"  [MISSED] {suite}/{m.name}: PROOF failed but witness={wit_val!r} (rc={w_rc})", file=sys.stderr)
            else:
                caught += 1
                print(f"  [caught] {suite}/{m.name}: proof=SOME PROOFS FAIL ({loc}), witness={base_val} -> {wit_val}")
        finally:
            shutil.rmtree(tmp_dir, ignore_errors=True)

    print(f"  summary ({suite}): {caught}/{total} caught")
    return 0 if (total > 0 and caught == total) else 1


def main(argv: Optional[List[str]] = None) -> int:
    parser = argparse.ArgumentParser(description="Self-verify all active ledger witnessed mutants.")
    parser.add_argument("--root", default=None, help="Repository root containing test/bend")
    parser.add_argument("--bend-bin", default=None, help="Explicit path to bend 2.0.40 binary")
    args = parser.parse_args(argv)

    script_dir = os.path.dirname(os.path.abspath(__file__))
    repo_root = args.root or os.path.abspath(os.path.join(script_dir, "..", "..", ".."))
    bend_bin = resolve_bend_bin(args.bend_bin)
    return verify_all_mutants(repo_root, bend_bin)


if __name__ == "__main__":
    sys.exit(main())
