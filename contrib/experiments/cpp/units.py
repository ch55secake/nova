"""Fixed freestanding C++ experiment, not a general compiler wrapper."""

import concurrent.futures
import hashlib
import json
from pathlib import Path
import resource
import shutil
import subprocess
import sys
import time


OUT = Path("out")
FLAGS = ["-std=c++17", "-O2", "-ffreestanding", "-nostdinc", "-fno-exceptions",
         "-fno-rtti", "-fno-stack-protector", "-fno-lto", "-march=x86-64"]
TARGET = "x86_64-unknown-linux-gnu"
UNITS = range(8)
WIDTH = 400


def generate(i):
    # Only one translation unit depends on the edited seed. No SDK, runtime,
    # host headers or C++ types cross the unsigned 32-bit C ABI boundary.
    seed = int(Path("seed").read_text()) if i == 0 else i
    parts = ['static_assert(sizeof(unsigned)==4);']
    calls = []
    for j in range(WIDTH):
        name = f"f{j}"
        parts.append(f"static __attribute__((noinline)) unsigned {name}(unsigned x)"
                     f"{{return (x*{2*j+3}u+{seed}u)^(x>>{j%15+1});}}")
        calls.append(f"x={name}(x);")
    parts.append(f'extern "C" unsigned unit{i}(unsigned x){{{"".join(calls)}return x;}}')
    return "\n".join(parts).encode()


def check_object(path):
    with path.open("rb") as f:
        header = f.read(20)
    # ELF64, little-endian, current version, ET_REL, EM_X86_64.
    if header[:7] != b"\x7fELF\x02\x01\x01" or header[16:] != b"\x01\x00\x3e\x00":
        sys.exit(f"refusing incompatible object: {path}")


def compile_batch(side, cached=False, jobs=4):
    cross = side in ("cross", "all-cross")
    driver = ["clang++", "--target=" + TARGET] if cross else ["g++"]
    triple = subprocess.check_output(driver + ["-dumpmachine"], text=True).strip()
    if triple not in (TARGET, "x86_64-linux-gnu"):
        sys.exit("unexpected compiler target: " + triple)
    dest = OUT / side
    dest.mkdir(parents=True, exist_ok=True)
    cache = OUT / "cache"
    if cached:
        cache.mkdir(exist_ok=True)
    compiler = subprocess.check_output(driver + ["--version"])

    def compile_one(i):
        data = generate(i)
        src = OUT / f"unit{i}.cpp"
        obj = dest / f"{i}.o"
        src.write_bytes(data)
        # Fixture-only cache in a private scratch checkout with a fixed
        # compiler installation and no external inputs or includes.
        key = hashlib.sha256(compiler + json.dumps([triple, FLAGS, i]).encode() + data)
        stored = cache / key.hexdigest()
        if cached and stored.is_file():
            shutil.copyfile(stored, obj)
            check_object(obj)
            return 0
        subprocess.run(driver + FLAGS + ["-c", src, "-o", obj], check=True)
        check_object(obj)
        if cached:
            tmp = stored.with_suffix(".tmp")
            shutil.copyfile(obj, tmp)
            tmp.replace(stored)
        return 1

    indexes = UNITS if side in ("single", "all-cross") else UNITS[int(cross)::2]
    with concurrent.futures.ThreadPoolExecutor(max_workers=jobs) as pool:
        return sum(pool.map(compile_one, indexes))


def verify(layout):
    objects = []
    code = ["#include <cstdio>"]
    expected = 0
    seed = int(Path("seed").read_text())
    for i in UNITS:
        side = ("cross" if i % 2 else "native") if layout == "split" else layout
        obj = OUT / side / f"{i}.o"
        check_object(obj)
        objects.append(obj)
        code.append(f'extern "C" unsigned unit{i}(unsigned);')
        x = i + 1
        for j in range(WIDTH):
            x = ((x * (2*j+3) + (i or seed)) ^ (x >> (j%15+1))) & 0xffffffff
        expected ^= x
    expr = "^".join(f"unit{i}({i+1})" for i in UNITS)
    code.append(f'int main(){{std::printf("%u\\n",{expr});}}')
    main = OUT / "main.cpp"
    main.write_text("\n".join(code))
    subprocess.run(["g++", main, *objects, "-o", OUT / "run"], check=True)
    result = int(subprocess.check_output([OUT / "run"]))
    if result != expected:
        sys.exit(f"wrong result: {result} != {expected}")
    return result


def main(mode):
    start = time.monotonic()
    count = 0
    result = None
    if mode in ("single", "cache"):
        jobs = int(sys.argv[2]) if len(sys.argv) == 3 else 8
        count = compile_batch("single", mode == "cache", jobs)
        result = verify("single")
    elif mode in ("native", "cross"):
        count = compile_batch(mode)
    elif mode == "all-cross":
        count = compile_batch(mode, jobs=8)
    elif mode in ("verify", "verify-cross"):
        result = verify("split" if mode == "verify" else "all-cross")
    else:
        sys.exit("unknown fixture mode")
    r = resource.getrusage(resource.RUSAGE_CHILDREN)
    print(json.dumps(dict(mode=mode, compiled=count, result=result,
                          wall=round(time.monotonic()-start, 3),
                          cpu=round(r.ru_utime+r.ru_stime+time.process_time(), 3))))


if __name__ == "__main__":
    try:
        main(sys.argv[1])
    except subprocess.CalledProcessError as exc:
        sys.exit(exc.returncode if exc.returncode > 0 else 128-exc.returncode)
