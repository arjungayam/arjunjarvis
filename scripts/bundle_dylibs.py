#!/usr/bin/env python3
"""Copy a Mach-O file's non-system libraries into an app bundle and rewrite
every reference so nothing points at Homebrew or the Go module cache.

    bundle_dylibs.py <Contents dir> <file> [<file> ...]

Each <file> is either a path already inside the bundle, or SRC=DESTDIR to
copy SRC (e.g. brew's whisper-server) into the bundle first; its original
location is still used to resolve @rpath and @loader_path. Libraries it needs
(transitively) are copied to Contents/Frameworks and referenced as
@rpath/<name>; each file gets an rpath that reaches Frameworks from where it
sits. System libraries (/usr/lib, /System) are left alone.
"""
import os
import re
import shutil
import subprocess
import sys


def run(*args):
    return subprocess.run(args, check=True, capture_output=True, text=True).stdout


def deps(path):
    """Install names this file links against (excluding its own id)."""
    out = run("otool", "-L", path).splitlines()[1:]
    names = [l.strip().split(" (")[0] for l in out if l.strip()]
    own = run("otool", "-D", path).splitlines()[1:]
    own = own[0].strip() if own else None
    return [n for n in names if n != own]


def rpaths(path):
    out = run("otool", "-l", path)
    return re.findall(r"cmd LC_RPATH\n\s+cmdsize \d+\n\s+path (.+?) \(offset", out)


def is_system(name):
    return name.startswith("/usr/lib/") or name.startswith("/System/")


def resolve(name, origin, origin_rpaths):
    """Find the real file for an install name as seen from `origin`'s
    ORIGINAL location (before it was copied)."""
    here = os.path.dirname(origin)
    candidates = []
    if name.startswith("@rpath/"):
        rest = name[len("@rpath/"):]
        for rp in origin_rpaths:
            rp = rp.replace("@loader_path", here).replace("@executable_path", here)
            candidates.append(os.path.join(rp, rest))
    elif name.startswith("@loader_path/") or name.startswith("@executable_path/"):
        candidates.append(os.path.join(here, name.split("/", 1)[1]))
    else:
        candidates.append(name)
    for c in candidates:
        if os.path.exists(c):
            return os.path.realpath(c)
    raise SystemExit(f"cannot resolve {name} needed by {origin} (rpaths {origin_rpaths})")


def unpin_backend_dir(path):
    """ggml has its install dir compiled in (GGML_BACKEND_DIR, e.g.
    /opt/homebrew/Cellar/ggml/0.26.0/libexec) and searches it for backends
    before the executable's own directory. Overwrite that string, keeping its
    length, with a path that can't exist, so the bundle always loads the
    backends next to whisper-server, on this Mac and on Macs without brew.
    The file is re-signed afterwards."""
    with open(path, "rb") as f:
        data = f.read()
    pattern = re.compile(rb"(?:/opt/homebrew|/usr/local)/Cellar/ggml/[^\x00]+/libexec\x00")
    hits = pattern.findall(data)
    if not hits:
        return
    for hit in hits:
        n = len(hit) - 1
        repl = (b"/nonexistent-ggml-backend-dir" + b"x" * n)[:n] + b"\x00"
        data = data.replace(hit, repl)
    with open(path, "wb") as f:
        f.write(data)
    print(f"unpinned ggml backend dir in {os.path.basename(path)}")


def main():
    contents = os.path.abspath(sys.argv[1])
    frameworks = os.path.join(contents, "Frameworks")
    os.makedirs(frameworks, exist_ok=True)
    # (bundle path, original path) pairs still to process
    queue = []
    for arg in sys.argv[2:]:
        if "=" in arg:
            src, destdir = arg.split("=", 1)
            src = os.path.realpath(src)
            os.makedirs(destdir, exist_ok=True)
            dest = os.path.abspath(os.path.join(destdir, os.path.basename(src)))
            shutil.copy2(src, dest)
            queue.append((dest, src))
        else:
            f = os.path.abspath(arg)
            queue.append((f, f))
    done = set()
    while queue:
        path, orig = queue.pop()
        if path in done:
            continue
        done.add(path)
        os.chmod(path, 0o755)
        orig_rpaths = rpaths(orig)
        for name in deps(path):
            if is_system(name):
                continue
            real = resolve(name, orig, orig_rpaths)
            base = os.path.basename(name)
            target = os.path.join(frameworks, base)
            if not os.path.exists(target):
                shutil.copy2(real, target)
                os.chmod(target, 0o755)
                run("install_name_tool", "-id", "@rpath/" + base, target)
                queue.append((target, real))
            if name != "@rpath/" + base:
                run("install_name_tool", "-change", name, "@rpath/" + base, path)
        unpin_backend_dir(path)
        # Replace all rpaths with one that reaches Frameworks from here.
        for rp in rpaths(path):
            run("install_name_tool", "-delete_rpath", rp, path)
        rel = os.path.relpath(frameworks, os.path.dirname(path))
        run("install_name_tool", "-add_rpath", "@loader_path/" + rel if rel != "." else "@loader_path", path)


if __name__ == "__main__":
    main()
