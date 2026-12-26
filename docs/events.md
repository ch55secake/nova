# JSON build events

Use `--json` before the workload to consume a build from another process:

```sh
nova run --json -- cargo test -- --nocapture
nova --json make build
```

Nova writes one UTF-8 JSON object per line to stdout. Both command output
streams are carried in events. Nova, SSH and transfer diagnostics go to
the process's stderr. Inherit stderr or drain it separately.

## Version 1

Every event has `version` (integer `1`), `type` and `build_id` (a string).
The ID stays the same throughout a build. Pass a decimal ID to
`nova history show ID`. If no history record was available at the start,
the ID begins with `local-` and is only for correlating events.

Read events in order and ignore additional fields and unknown event types.

| Type | Fields |
| --- | --- |
| `phase` | `phase` and `elapsed_ns` since the invocation started. The `preparing` event also includes `builder` and the workload's `argv` array. |
| `workspace` | Assigned `builder`, `workspace_id`, builder `platform`, job limit at admission (`max_jobs`), absolute `local_root` and `remote_root`, and project-relative working directory `dir`. |
| `output` | `stream` (`stdout` or `stderr`), `encoding` (`utf8` or `base64`) and `data`. |
| `artifact` | Project-relative `path` and `size_bytes` for each installed file or directory. |
| `result` | Final `status`, `exit_code`, `builder` (if selected), `timings_ns`, `upload` and `download`. See below for failure fields. |

Phases proceed through `preparing`, `queued`, `syncing`, `running` and,
when requested after success, `retrieving`. The worker reports its workspace
before `syncing`. A failure can end the stream at any step. Configuration or
builder selection errors can produce just a `result`.

The `preparing` event names the preferred builder. After
[overflow](configuration.md#overflow-to-a-second-builder), the `workspace`
and `result` events name the builder that took the job. The build ID stays
the same. A result before builder selection can omit `builder`.

Output chunks can contain multiple lines or part of a line. For example:

```json
{"version":1,"build_id":"42","type":"output","stream":"stderr","encoding":"utf8","data":"./main.go:8:3: undefined: run\n"}
```

Decode each chunk to bytes, then concatenate or incrementally decode each
stream separately. A chunk that splits a UTF-8 character or contains binary
data uses standard base64. Nova preserves the command's bytes and paths.

To locate an absolute diagnostic inside `remote_root`, replace that directory
prefix with `local_root`. Resolve command-relative paths such as `./main.go`
against `local_root/dir`. Use the mapping from this build: even commands
from the same checkout can run in different remote workspaces.

## Reading the result

`status` is `succeeded`, `failed`, `cancelled` or `interrupted`. `exit_code`
is Nova's process exit status. `command_exit_code` reports the workload's
status when available. For example, a missing artifact can yield
`command_exit_code: 0`, `exit_code: 1` and `failed_phase: "retrieving"`.
Unsuccessful builds include `failed_phase`. Nova errors also include `error`.
Ctrl+C cancels the command and returns 130.

`timings_ns` contains `queue`, `sync`, `execution`, `retrieval` and `total`
in nanoseconds. `upload` and `download` each contain `files` and `bytes`,
using the same [measurements as history](configuration.md#local-build-history).

When process accounting is available, `usage` includes worker `setup_ns`,
`process_ns`, `cpu_ns`, `max_rss_bytes` and `memory_pressure`. CPU can
exceed elapsed time. Maximum RSS is the OS high-water mark, not the sum
of simultaneous processes. Optional `cargo_seeded` and `sccache_configured`
indicate a restored private seed and an installed wrapper respectively.
Neither counts compiler cache hits. See [build profiles](profiling.md).

A complete stream ends with exactly one `result`. Treat EOF without it as
incomplete, even if output looks successful. CLI syntax errors can fail
before a build starts.

```python
import base64
import json
import subprocess
import sys

proc = subprocess.Popen(
    ["nova", "run", "--json", "--", "make", "build"], stdout=subprocess.PIPE
)
result = None
for line in proc.stdout:
    event = json.loads(line)
    if event["type"] == "output":
        data = event["data"]
        chunk = base64.b64decode(data) if event["encoding"] == "base64" else data.encode()
        out = sys.stdout.buffer if event["stream"] == "stdout" else sys.stderr.buffer
        out.write(chunk)
        out.flush()
    elif event["type"] == "result":
        result = event

code = proc.wait()
if result is None or result["exit_code"] != code:
    raise SystemExit("Missing or inconsistent Nova result")
raise SystemExit(code)
```
