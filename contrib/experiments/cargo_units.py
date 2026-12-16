#!/usr/bin/env python3
"""Disposable Cargo experiment. No scheduler hooks or persistent service."""

import contextlib
import hashlib
import json
import os
from pathlib import Path
import resource
import shutil
import subprocess
import sys
import tempfile
import time


def leaf(args):
    """Only registry libraries without externs, generated inputs or host tools."""
    if "--crate-type" not in args or args[args.index("--crate-type") + 1] != "lib":
        return False
    if "OUT_DIR" in os.environ or "--extern" in args or "--target" in args:
        return False
    return ("--emit=dep-info,metadata,link" in args and "--out-dir" in args
            and any("/registry/src/" in a and a.endswith(".rs") for a in args))


def worker(args):
    # Loopback: same rustc, read-only registry and sysroot. Use a private
    # output tree. Only publish completed units; no retry after dispatch.
    if not leaf(args):
        os.execvp(args[0], args)
    start = time.monotonic()
    index = args.index("--out-dir") + 1
    dest = Path(args[index])
    with tempfile.TemporaryDirectory(dir=os.environ["UNIT_STAGE"]) as stage:
        args[index] = stage
        sent = set()
        # Preserve Cargo's inherited jobserver descriptors in the child.
        with subprocess.Popen(args, stderr=subprocess.PIPE, close_fds=False) as child:
            for line in child.stderr:
                # Cargo may read metadata as soon as rustc announces it.
                # Publish it before relaying the corresponding JSON event.
                event = json.loads(line) if line.startswith(b'{"$message_type":"artifact"') else {}
                if "artifact" in event:
                    path = Path(event["artifact"])
                    publish(path, dest, stage)
                    sent.add(path)
                sys.stderr.buffer.write(line.replace(os.fsencode(stage), os.fsencode(dest)))
                sys.stderr.buffer.flush()
        if child.returncode:
            return child.returncode if child.returncode > 0 else 128 - child.returncode
        for path in Path(stage).iterdir():
            if path not in sent:
                publish(path, dest, stage)
        size = sum(p.stat().st_size for p in Path(stage).iterdir())
        with open(os.environ["UNIT_LOG"], "a") as log:
            print(size, time.monotonic() - start, file=log)
    return 0


def publish(path, dest, stage):
    if path.parent != Path(stage) or not path.is_file():
        raise ValueError("unexpected rustc output")
    tmp = dest / (path.name + ".partial")
    if path.suffix == ".d":
        tmp.write_bytes(path.read_bytes().replace(os.fsencode(stage), os.fsencode(dest)))
    else:
        shutil.copyfile(path, tmp)
    tmp.replace(dest / path.name)


def cpu():
    r = resource.getrusage(resource.RUSAGE_CHILDREN)
    return r.ru_utime + r.ru_stime


@contextlib.contextmanager
def server(env):
    # Keep the private server a child of the experiment, so wait4 CPU
    # accounting includes cache work and cancellation reaches the compiler.
    address = Path(env["SCCACHE_SERVER_UDS"])
    address.unlink(missing_ok=True)
    with subprocess.Popen(["sccache"], env=dict(env, SCCACHE_START_SERVER="1",
                                                SCCACHE_NO_DAEMON="1")) as proc:
        try:
            for _ in range(500):
                if address.is_socket():
                    break
                if proc.poll() is not None:
                    raise RuntimeError("sccache server exited")
                time.sleep(0.01)
            else:
                raise TimeoutError("sccache socket")
            yield
            subprocess.run(["sccache", "--stop-server"], env=env, check=True)
            proc.wait(timeout=10)
        finally:
            if proc.poll() is None:
                proc.kill()


def measure(mode, phase, env, package, binary):
    log = Path(env["UNIT_LOG"])
    log.write_text("")
    before = cpu()
    count = 0
    cmd = ["cargo", "build", "--locked", "--offline", "-p", package, "--message-format=json-render-diagnostics"]
    with server(env) if mode == "cache" else contextlib.nullcontext():
        start = time.monotonic()
        with subprocess.Popen(cmd, env=env, stdout=subprocess.PIPE) as child:
            for line in child.stdout:
                msg = json.loads(line)
                if msg["reason"] == "compiler-artifact" and not msg["fresh"]:
                    count += 1
        if child.returncode:
            raise SystemExit(child.returncode if child.returncode > 0 else 128-child.returncode)
        wall = time.monotonic() - start
    work = cpu() - before
    units = [line.split() for line in log.read_text().splitlines()]
    exe = Path(env["CARGO_TARGET_DIR"]) / "debug" / binary
    version = subprocess.check_output([exe, "--version"]).strip()
    print(json.dumps(dict(mode=mode, phase=phase, wall=round(wall, 3), cpu=round(work, 3),
                          rebuilt=count, delegated=len(units), returned=sum(int(u[0]) for u in units),
                          longest=round(max((float(u[1]) for u in units), default=0), 3),
                          version=hashlib.sha256(version).hexdigest()[:12])), flush=True)


def experiment(root, package, binary, edit):
    source = Path(edit)
    original = source.read_bytes()
    env = dict(os.environ, CARGO_TARGET_DIR=str(root / "target"), UNIT_STAGE=str(root),
               UNIT_LOG=str(root / "units"), SCCACHE_DIR=str(root / "cache"),
               SCCACHE_SERVER_UDS=str(root / "socket"), SCCACHE_ALLOW_INCREMENTAL="1")
    for mode in ("single", "loopback", "cache"):
        if mode == "loopback":
            env["RUSTC_WRAPPER"] = str(Path(__file__).resolve())
        if mode == "cache":
            env["RUSTC_WRAPPER"] = shutil.which("sccache")
        try:
            if mode == "cache":
                measure(mode, "populate", env, package, binary)
                shutil.rmtree(env["CARGO_TARGET_DIR"])
            for phase in ("cold", "warm", "edited"):
                if phase == "edited":
                    source.write_bytes(original + b"\n")
                measure(mode, phase, env, package, binary)
        finally:
            source.write_bytes(original)
        shutil.rmtree(env["CARGO_TARGET_DIR"])


if __name__ == "__main__":
    if "UNIT_STAGE" in os.environ:
        sys.exit(worker(sys.argv[1:]))
    if len(sys.argv) != 4 or "SCCACHE_SERVER_PORT" in os.environ or "RUSTC_WRAPPER" in os.environ:
        sys.exit("expected PACKAGE BINARY EDIT in a disposable checkout without wrappers")
    with tempfile.TemporaryDirectory(prefix="units-", dir="/tmp") as directory:
        experiment(Path(directory).resolve(), *sys.argv[1:])
