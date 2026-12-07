#!/usr/bin/env python3
"""Run SWE-bench Lite instances through any agent command and score them locally (no Docker images).

    swebench_local.py --data lite.jsonl --repos sympy/sympy,pytest-dev/pytest --limit 20 \
        --agent 'harness -p "$BENCH_PROMPT"' --out results/hx.jsonl [--validate]

Per instance: shallow-fetch the repo at base_commit, build a venv with uv, run the agent in the checkout
(prompt in $BENCH_PROMPT and stdin), then apply the maintainers' test_patch and run the tests. Resolved means every
FAIL_TO_PASS test passes and no PASS_TO_PASS test fails. --validate applies the gold patch instead of an agent, to
drop instances whose environment cannot be rebuilt here.
"""
import argparse, concurrent.futures as cf, json, os, re, shutil, subprocess, sys, tempfile, time
import xml.etree.ElementTree as ET

def sh(cmd, cwd=None, env=None, timeout=900, inp=None):
    try:
        p = subprocess.run(cmd, shell=True, cwd=cwd, env=env, capture_output=True, text=True, timeout=timeout, input=inp, executable="/bin/bash")
        return p.returncode, (p.stdout + p.stderr)
    except subprocess.TimeoutExpired as e:
        return 124, "timeout"

def jl(x):
    return json.loads(x) if isinstance(x, str) else x

def py_for(repo, version):
    try: v = tuple(int(p) for p in version.split(".")[:2])
    except Exception: v = (9, 9)
    if repo == "sympy/sympy": return "3.9" if v <= (1, 9) else "3.11"
    return "3.9"

def setup(inst, root):
    repo = inst["repo"]; d = os.path.join(root, inst["instance_id"]); shutil.rmtree(d, ignore_errors=True); os.makedirs(d)
    rc, out = sh(f"git init -q && git remote add origin https://github.com/{repo}.git && git fetch -q --depth 1 origin {inst['base_commit']} && git checkout -q FETCH_HEAD", cwd=d, timeout=600)
    if rc: return None, "clone: " + out[-300:]
    venv = os.path.join(root, "venv-" + inst["instance_id"])
    rc, out = sh(f"uv venv -q --python {py_for(repo, str(inst['version']))} {venv}")
    if rc: return None, "venv: " + out[-300:]
    pip = f"uv pip install -q --python {venv}/bin/python"
    if repo == "sympy/sympy":
        cmds = [f"{pip} pytest mpmath 'setuptools<70'"]
    elif repo == "pytest-dev/pytest":
        cmds = [f"SETUPTOOLS_SCM_PRETEND_VERSION={inst['version']} {pip} -e . 'setuptools<70' hypothesis xmlschema attrs"]
    else:
        cmds = [f"{pip} -e . pytest"]
    for c in cmds:
        rc, out = sh(c, cwd=d, timeout=900)
        if rc: return None, "install: " + out[-300:]
    # No history: the fix is not in the repository.
    sh("rm -rf .git && git init -q && git add -A && git -c user.name=b -c user.email=b@b commit -qm base", cwd=d)
    return (d, venv), ""

def test_files(patch):
    return sorted(set(re.findall(r"^diff --git a/(\S+) b/", patch, re.M)))

def score(inst, d, venv):
    env = {**os.environ, "PATH": f"{venv}/bin:" + os.environ["PATH"], "VIRTUAL_ENV": venv}
    patch = inst["test_patch"]
    pf = os.path.join(d, ".test_patch.diff"); open(pf, "w").write(patch)
    # Restore the test files the patch touches to base, then apply the patch (an agent may have edited them).
    files = [f for f in test_files(patch) if os.path.exists(os.path.join(d, f))]
    if files: sh("git checkout -q HEAD -- " + " ".join(files), cwd=d)
    rc, out = sh("git apply .test_patch.diff", cwd=d)
    if rc: return False, "test_patch does not apply: " + out[-200:]
    tfiles = [f for f in test_files(patch) if f.endswith(".py")]
    xml = os.path.join(d, ".junit.xml")
    rc, out = sh(f"python -m pytest -q -p no:cacheprovider --junitxml={xml} -o junit_family=xunit1 " + " ".join(tfiles), cwd=d, env=env, timeout=1500)
    if not os.path.exists(xml): return False, "no junit: " + out[-300:]
    res = {}
    for tc in ET.parse(xml).getroot().iter("testcase"):
        ok = not any(c.tag in ("failure", "error") for c in tc)
        res[(tc.get("classname", "") + "::" + tc.get("name", ""))] = ok
        res.setdefault("::" + tc.get("name", ""), ok); res["::" + tc.get("name", "") ] = res["::" + tc.get("name", "")] and ok
    def passed(tid):
        if tid in res: return res[tid]
        # sympy lists bare function names; pytest ids look like path::name or path::Class::name.
        name = tid.split("::")[-1]
        name = re.sub(r"\[.*", "", name) if "[" not in tid else name
        for k, v in res.items():
            if k.endswith("::" + tid.split("::")[-1]) or k.endswith("." + tid.replace("::", ".")): return v
        return None
    f2p, p2p = jl(inst["FAIL_TO_PASS"]), jl(inst["PASS_TO_PASS"])
    bad = [t for t in f2p if passed(t) is not True] + [t for t in p2p if passed(t) is False]
    return (not bad), ("ok" if not bad else "failing: " + ", ".join(bad[:5]))

def prompt(inst):
    return (f"You are working in a checkout of the {inst['repo']} repository (a git working tree, in the current directory).\n"
            "Resolve the issue below by changing the library's source code so that the behaviour it describes is fixed.\n"
            "Do not modify or add tests: the repository's own tests are replaced by the maintainers' versions when your work is checked. "
            "Keep the change minimal and do not break existing behaviour. When you are done, say briefly what you changed.\n\n"
            f"<issue>\n{inst['problem_statement'].strip()}\n</issue>\n")

def run_one(inst, a, root):
    t0 = time.time(); r = {"instance": inst["instance_id"], "agent": a.name, "resolved": False}
    try:
        got, err = setup(inst, root)
        if not got: r["status"] = "setup failed"; r["detail"] = err; return r
        d, venv = got
        if a.validate:
            open(os.path.join(d, ".gold.diff"), "w").write(inst["patch"])
            rc, out = sh("git apply .gold.diff", cwd=d)
            if rc: r["status"] = "gold does not apply"; r["detail"] = out[-200:]; return r
        else:
            env = {**os.environ, "PATH": f"{venv}/bin:" + os.environ["PATH"], "VIRTUAL_ENV": venv, "BENCH_PROMPT": prompt(inst)}
            t1 = time.time()
            rc, out = sh(a.agent, cwd=d, env=env, timeout=a.timeout, inp=prompt(inst))
            r["agent_seconds"] = round(time.time() - t1, 1); r["agent_exit"] = rc; r["answer"] = out[-400:]
            rc, diff = sh("git diff HEAD --stat", cwd=d); r["diffstat"] = diff.strip()[-300:]
        ok, detail = score(inst, d, venv)
        r["resolved"] = ok; r["status"] = "scored"; r["detail"] = detail
    except Exception as e:
        r["status"] = "error"; r["detail"] = repr(e)
    finally:
        r["seconds"] = round(time.time() - t0, 1)
        if not a.keep:
            shutil.rmtree(os.path.join(root, inst["instance_id"]), ignore_errors=True)
            shutil.rmtree(os.path.join(root, "venv-" + inst["instance_id"]), ignore_errors=True)
    return r

def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--data", required=True); ap.add_argument("--repos", default=""); ap.add_argument("--ids", default="")
    ap.add_argument("--limit", type=int, default=0); ap.add_argument("--only-file", default="")
    ap.add_argument("--agent", default=""); ap.add_argument("--name", default="agent")
    ap.add_argument("--out", required=True); ap.add_argument("--parallel", type=int, default=4)
    ap.add_argument("--timeout", type=int, default=1200); ap.add_argument("--validate", action="store_true"); ap.add_argument("--keep", action="store_true")
    a = ap.parse_args()
    rows = [json.loads(l) for l in open(a.data)]
    if a.repos: rows = [r for r in rows if r["repo"] in a.repos.split(",")]
    if a.ids: rows = [r for r in rows if r["instance_id"] in a.ids.split(",")]
    if a.only_file: only = set(open(a.only_file).read().split()); rows = [r for r in rows if r["instance_id"] in only]
    if a.limit: rows = rows[:a.limit]
    root = tempfile.mkdtemp(prefix="swe-")
    done = set()
    if os.path.exists(a.out): done = {json.loads(l)["instance"] for l in open(a.out)}
    rows = [r for r in rows if r["instance_id"] not in done]
    with cf.ThreadPoolExecutor(a.parallel) as ex, open(a.out, "a") as f:
        for r in ex.map(lambda i: run_one(i, a, root), rows):
            f.write(json.dumps(r) + "\n"); f.flush()
            print(r["instance"], r["status"], "RESOLVED" if r["resolved"] else r.get("detail", "")[:100], r["seconds"], flush=True)
    shutil.rmtree(root, ignore_errors=True)

main()
