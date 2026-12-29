# Executed with -I -S in a private snapshot. Never import user modules or
# collect tests during a preview. An empty inventory keeps the original argv.
import ast
import json
import os
import sys


def imports(source):
    names = set()
    dynamic = {"__import__", "eval", "exec", "pytest_plugins"}
    for node in ast.walk(ast.parse(source)):
        if isinstance(node, (ast.Import, ast.ImportFrom)):
            if isinstance(node, ast.ImportFrom) and node.module:
                names.update(node.module.split("."))
            for item in node.names:
                names.update(item.name.split("."))
        elif isinstance(node, ast.Name) and node.id in dynamic:
            return None
        elif isinstance(node, ast.Attribute) and node.attr in dynamic:
            return None
        elif isinstance(node, ast.FunctionDef) and node.name == "load_tests":
            return None
    if names.intersection(dynamic | {"*", "importlib", "runpy", "pkgutil"}):
        return None
    return sorted(names)


def inventory():
    files = {}
    budget = 16 << 20
    for root, dirs, names in os.walk(".", onerror=fail):
        dirs[:] = [d for d in dirs if d not in {".git", "__pycache__"}]
        if any(os.path.islink(os.path.join(root, d)) for d in dirs):
            return None
        for name in names:
            path = os.path.relpath(os.path.join(root, name))
            if sys.argv[1] == "pytest" and name in {
                "pytest.ini", ".pytest.ini", "pytest.toml", ".pytest.toml",
                "pyproject.toml", "setup.cfg", "tox.ini", "conftest.py"
            }:
                return None
            if not name.endswith(".py"):
                continue
            if os.path.islink(path) or len(files) >= 1024:
                return None
            with open(path, "rb") as f:
                source = f.read(budget + 1)
            budget -= len(source)
            if budget < 0:
                return None
            files[path] = imports(source)
            if files[path] is None:
                return None
    return files


def fail(error):
    raise error


try:
    print(json.dumps(inventory()))
except (OSError, SyntaxError, ValueError, RecursionError):
    print("null")
