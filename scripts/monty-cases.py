"""Read Monty's reviewed fixture metadata without executing the Python files."""

import ast
from collections import Counter
import json
from pathlib import Path
import re
import sys

# Keep the test-only modules out of the published worker. Resolve this list
# again on every upgrade and require each expected failure to match in Go.
BOUNDARIES = {
    "functools__gc.py": "gc",
    "itertools__gc.py": "gc",
    "refcount__exec_namespace.py": "gc",
    "refcount__generators.py": "gc",
    "refcount__map_filter.py": "gc",
    "json__dumps_recursion.py": "recursion",
    "recursion__deep_copy.py": "recursion",
    "recursion__deep_repr.py": "recursion",
    "recursion__limit_depth.py": "recursion",
    "open__fs.py": "list-sync",
    "bytes__percent_format.py": "memory",
    "int__to_bytes_from_bytes.py": "memory",
    "str__percent_format.py": "memory",
}


def exception_text(expression):
    call = ast.parse(expression, mode="eval").body
    if not (isinstance(call, ast.Call) and isinstance(call.func, ast.Name)
            and len(call.args) <= 1 and not call.keywords):
        raise ValueError(f"unexpected exception fixture {expression!r}")
    arg = ast.literal_eval(call.args[0]) if call.args else None
    return call.func.id + (f": {arg}" if arg is not None and str(arg) else "")


def parse(path):
    code = path.read_text(encoding="utf-8").rstrip("\n")
    header = code.partition("# ///\n")[0] if code.startswith("# /// monty\n") else ""
    flags = dict(re.findall(r"^# ([a-z-]+) = (.+)$", header, re.MULTILINE))
    unsupported = flags.keys() - {
        "call-external", "mount-fs", "timezone", "gc-interval", "run-async",
        "skip-cpython-windows", "cpython-requires-decimal", "cpython-main-module", "xfail",
    }
    if unsupported or "monty" in flags.get("xfail", ""):
        raise ValueError(f"review fixture header for {path.name}: {flags}")
    kind, expected = "execute", ""
    source, marker, tail = code.partition('"""\nTRACEBACK:\n')
    if marker:
        kind = "traceback"
        expected, end, _ = tail.partition('\n"""')
        if not end:
            raise ValueError(f"truncated traceback in {path.name}")
        source = source.rstrip()
    else:
        body, _, last = code.rpartition("\n")
        match = re.fullmatch(r"# (ref-counts|Raise|Return(?:\.\w+)?)=(.*)", last)
        if match:
            kind, expected = match.groups()
            source = body
            if kind == "Raise":
                expected = exception_text(expected)
        elif re.match(r"^# [\w.-]+\s*=", last):
            raise ValueError(f"review fixture expectation in {path.name}: {last!r}")
    return dict(name=path.name, source=source, kind=kind, expected=expected,
                gc=int(flags.get("gc-interval", 0)),
                external=flags.get("call-external") == "true",
                mount=flags.get("mount-fs") == "true",
                zone=ast.literal_eval(flags["timezone"]) if "timezone" in flags else "",
                boundary=BOUNDARIES.get(path.name, ""))


def main(directory, reference_path):
    # The Go root package compares these tracebacks directly to Rust's
    # resumable API. Every other program runs through the fixture host.
    reference = json.loads(Path(reference_path).read_text(encoding="utf-8"))
    traces = {c["name"]: c["source"] for c in reference}
    cases = []
    counts = Counter()
    for path in sorted(Path(directory).glob("*.py")):
        case = parse(path)
        if path.name in traces:
            if case["kind"] != "traceback" or traces.pop(path.name) != case["source"]:
                raise ValueError(f"inconsistent Rust reference for {path.name}")
            continue
        cases.append(case)
        counts[case["boundary"] or case["kind"]] += 1
    missing = BOUNDARIES.keys() - {case["name"] for case in cases}
    if missing or traces or not cases or not reference:
        raise ValueError(f"review fixture selection: {missing=}, leftover traces={list(traces)}")
    print(f"Checking {len(cases)} additional programs: {dict(counts)}", file=sys.stderr)
    json.dump(cases, sys.stdout)


if __name__ == "__main__":
    main(*sys.argv[1:])
