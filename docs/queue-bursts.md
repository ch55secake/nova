# Queue waits during concurrent builds

In [#81](https://github.com/ch55secake/nova/issues/81), one check waited
24m56.5s. Two effects matter: how long until **any** compatible slot opens,
and how many other submissions win it before this check does.

## What the history shows

Reconstructing the longest wait from local history, relative to submission:

| Elapsed | Observation on the eventual winning builder |
| ---: | --- |
| 0:00 | Two earlier builds were already running. |
| 16:54 | The first finished. A later submission ran next. |
| 18:18 | Another later submission started and ran past the end of the wait. |
| 21:33 | The second original build finished. A third later submission ran next. |
| 24:56 | That job was cancelled and the waiting check got through. |

Times approximate slot use from build end times and recorded sync, execution
and retrieval durations. With two usable slots, the first 16m54s are consistent
with saturation. The remaining roughly eight minutes included three overtakes,
not an eight-minute idle gap. Workers independently retry nonblocking locks
every 100 ms (`internal/worker/reservation.go`); there is no FIFO guarantee.
History lacks the live slot limit, competing offers and free space, so this
doesn't prove that two slots were the limit or that another eligible builder
was idle. No affinity hold was recorded for any of the three outliers.

Two of the three waits over five minutes had failed overflow records with
no trigger reason or start timestamp. The third had no pressure record.
In the surrounding run of 51 pressure records, 50 failed before recording a
trigger and one withdrew. A subsequent read-only provider check returned
HTTP 401. The original diagnostics had rotated out; the historical cause
is unknown.

An existing session triggers a lease check before the cold-start thresholds.
An ambiguous check failure ends that overflow attempt while the permanent
race continues. Only a confirmed missing lease (check exit 3) permits
replacement. `max_wait` triggers a start decision, not a queue deadline.
Check `nova providers status <provider>` and restore authentication on a
401 before judging whether increasing the start budget would help.

## Reproduce without a fleet

From the repository root on a supported worker platform:

```sh
make workers
go test ./internal/remote -run '^$' -bench QueueBurst -benchtime=1x -v
```

The benchmark uses local shell SSH stand-ins, separate temporary homes,
real workers, distinct workspace IDs and one slot per builder. Each job
starts on the automatic primary/direct-fallback path. Long jobs signal
readiness before the gate opens, then occupy their slots for two seconds.
Each check runs `sleep 0.05`. The overflow callbacks model a failed request
or an immediately available third worker, excluding provider policy and boot
time. No external provider is contacted.

One darwin/arm64 run, milliseconds rounded. Queue percentiles are nearest
rank over checks only (a single check has identical percentiles). First is
the first completed check; total includes the long jobs. Both start at gate
release. Use the custom metrics rather than Go's `ns/op`, which includes
starting the long jobs.

| Long | Checks | Scenario | Queue p50 | p95 | Max | First | Total |
| ---: | ---: | --- | ---: | ---: | ---: | ---: | ---: |
| 0 | 1 | Idle | <1 | <1 | <1 | 104 | 104 |
| 0 | 20 | Idle burst | 483 | 913 | 981 | 144 | 1165 |
| 1 | 1 | Free fallback | 21 | 21 | 21 | 105 | 2021 |
| 1 | 1 | Fallback below free-space floor | 2043 | 2043 | 2043 | 2138 | 2138 |
| 1 | 1 | Fallback missing required tool | 2044 | 2044 | 2044 | 2140 | 2140 |
| 2 | 1 | Saturated | 2043 | 2043 | 2043 | 2137 | 2137 |
| 2 | 20 | Saturated burst | 2422 | 2855 | 2931 | 2096 | 3098 |
| 2 | 20 | Failed overflow | 2418 | 2853 | 2935 | 2098 | 3086 |
| 2 | 20 | Warm overflow | 1086 | 1936 | 1937 | 312 | 2110 |

The two permanent workers each ran ten checks in the saturated burst.
The first result arrived 96 ms after the nominal hold ended; the rest
drained in about a second, similar to the idle burst. A free fallback
matched idle first-result time, but a free slot below the disk threshold
or missing a required tool could not help. A warm third worker took 18
checks. These timings show no sustained idle-capacity delay in the fixture;
they are not bounds on real SSH, storage cleanup or provisioning costs.

For the next incident, capture per-candidate offers, live slot limits,
storage rejection and the failed lease stage alongside queue time. That
would distinguish unavailable capacity from repeated lost races before
changing admission order or cancellation behavior.
