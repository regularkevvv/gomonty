"""Check the Monty dependency set or stage a new build-only runtime (Python 3.11+)."""

import argparse
import json
from pathlib import Path
import re
import subprocess
import tomllib

ROOT = Path(__file__).resolve().parents[1]
MANIFEST = ROOT / "internal/runtimebundle/manifests/current.json"
MONTY = "https://github.com/pydantic/monty.git"
RELEASES = "https://github.com/regularkevvv/gomonty/releases/download"


def read_toml(name):
    return tomllib.loads((ROOT / name).read_text())


def pins():
    deps = read_toml("Cargo.toml")["workspace"]["dependencies"]
    direct = {
        dep.get("package", name): dep
        for name, dep in deps.items()
        if name == "monty" or name.startswith("monty_")
    }
    if "monty" not in direct or any(dep.get("git") != MONTY for dep in direct.values()):
        raise SystemExit("All Monty dependencies must come from pydantic/monty")
    rev = direct["monty"].get("rev", "")
    if not re.fullmatch("[0-9a-f]{40}", rev) or any(dep.get("rev") != rev for dep in direct.values()):
        raise SystemExit("Pin all Monty crates to the same full commit")
    return direct, rev


def metadata():
    direct, rev = pins()
    packages = [
        pkg for pkg in read_toml("Cargo.lock")["package"]
        if pkg["name"] in direct or MONTY in pkg.get("source", "")
    ]
    if not direct.keys() <= {pkg["name"] for pkg in packages}:
        raise SystemExit("Cargo.lock is missing Monty dependencies")
    expected = f"git+{MONTY}?rev={rev}#{rev}"
    if any(pkg["source"] != expected for pkg in packages) or len({p["version"] for p in packages}) != 1:
        raise SystemExit("Cargo.lock has mixed or stale Monty packages")
    digest = subprocess.check_output(
        ["go", "run", "./internal/cmd/runtime-release", "source-digest"], cwd=ROOT, text=True
    ).strip()
    return {
        "monty_commit": rev,
        "monty_version": "v" + packages[0]["version"],
        "rust_toolchain": read_toml("rust-toolchain.toml")["toolchain"]["channel"],
        "native_source_sha256": digest,
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--rev", help="reviewed 40-character commit to pin across the workspace")
    parser.add_argument("--revision", type=int, default=1, help="runtime build number for this commit")
    parser.add_argument("--check", action="store_true", help="check only, without writing anything")
    args = parser.parse_args()
    if args.revision < 1 or (args.rev and (args.check or not re.fullmatch("[0-9a-f]{40}", args.rev))):
        parser.error("provide a positive revision and only pass --rev with a full SHA when staging")
    if args.rev:
        direct, old = pins()
        path = ROOT / "Cargo.toml"
        text = path.read_text()
        if text.count(old) != len(direct):
            raise SystemExit("Review the Monty pins in Cargo.toml before upgrading")
        path.write_text(text.replace(old, args.rev))
        # Preserve unrelated lockfile selections. Resolve additional upstream constraints explicitly.
        subprocess.run(["cargo", "metadata", "--format-version=1"], cwd=ROOT, stdout=subprocess.DEVNULL, check=True)

    manifest = json.loads(MANIFEST.read_text())
    meta = metadata()
    prefix = f"monty-{meta['monty_version']}-{meta['monty_commit'][:12]}-"
    if args.check:
        version = manifest["runtime_version"]
        if any(manifest[key] != value for key, value in meta.items()) or not re.fullmatch(
            re.escape(prefix) + "[1-9][0-9]*", version
        ):
            raise SystemExit("Stale runtime metadata. Run make stage-runtime after reviewing native changes.")
        tag = "runtime-" + version
        if (manifest["release_tag"] != tag or manifest["release_base_url"] != f"{RELEASES}/{tag}"
                or any(t["asset"] != f"gomonty-{tag}-{t['id']}.zip" for t in manifest["targets"])):
            raise SystemExit("Inconsistent release identity or asset names")
        print(tag, meta["monty_commit"], meta["native_source_sha256"])
        return

    version = prefix + str(args.revision)
    if manifest["runtime_version"] == version and not manifest.get("build_only"):
        raise SystemExit("This runtime already has artifacts. Increment REVISION for a new build.")
    tag = "runtime-" + version
    manifest.update(meta, runtime_version=version, release_tag=tag,
                    release_base_url=f"{RELEASES}/{tag}", build_only=True)
    for target in manifest["targets"]:
        target.update(asset=f"gomonty-{tag}-{target['id']}.zip", archive_sha256="", archive_size=0)
        for file in target["files"]:
            file.update(sha256="", size=0)
    MANIFEST.write_text(json.dumps(manifest, indent=2) + "\n")
    print(f"Staged {tag}. Only source builds are available until assembly verifies the assets.")


if __name__ == "__main__":
    main()
