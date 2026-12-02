# Load testing with `tools/bench`

`tools/bench` drives a running obs-srv with a weighted mix of read operations and, optionally, an append/edit write load, and prints latency tables. It talks to the service only through `pkg/api.Client`, so it measures what a real client sees.

## Usage

```sh
go run ./tools/bench --url http://127.0.0.1:8080 --token-file ~/.config/obs-cli/token \
    --duration 30s --concurrency 8
```

| Flag | Default | Meaning |
|---|---|---|
| `--url`, `--token-file` | required | Instance to read from and its bearer token file |
| `--duration` | `30s` | Read load length; `0` skips the read load (use with `--write-url`) |
| `--concurrency` | `8` | Read workers |
| `--queries` | none | File with one search query per line; default is words taken from note titles |
| `--mix` | `search=40,read=30,backlinks=10,grep=10,tasks=5,outline=5` | Operation weights (`search`, `read`, `backlinks`, `grep`, `tasks`, `outline`); weight 0 disables one |
| `--write-url` | none | Enables the write load against this **separate** instance |
| `--write-token-file` | `--token-file` | Token for `--write-url` |
| `--write-concurrency`, `--write-duration` | `4`, `30s` | Write workers and length |
| `--write-space` | `codex-mem` | Space whose notes the write load modifies |
| `--json FILE` | none | Also write the report as JSON |

Setup lists every note once (`ls`). Read operations: `search` (random query, limit 10), `read` and `outline` and `backlinks` (random note), `grep` (a title word, escaped as RE2, case-insensitive), `tasks` (status `todo`, limit 50).

## Write load

The write load **modifies notes**. Point `--write-url` at a throw-away instance over a copy of the data, never at the instance you care about. The tool refuses to start when `--write-url` and `--url` resolve to the same address (it treats `localhost` and `127.0.0.1`, trailing slashes and default ports as equal), but it cannot know whether a different address shares the same vault.

Each worker loops over random notes in the chosen space. Half the time it appends `bench <worker> <n> <timestamp>` (no sha). The other half it reads the note and edits, with the sha it read, the line it appended earlier (appending one first when it has none). A 409 conflict is counted separately and retried once after re-reading; a second conflict is given up and counted too.

After every successful write the tool polls `read` until the write is visible (the new sha256, or the worker's own line when another worker raced on the note) and reports that wait as the `visibility` row. The service rescans synchronously, so it should be about one read round trip.

Example, with a disposable instance on another port:

```sh
rsync -a --delete /path/to/vault-copy-source/ /tmp/vault-copy/
OBS_DATA_DIR=/tmp/vault-copy OBS_LISTEN=127.0.0.1:18096 obs-srv serve &
go run ./tools/bench --url http://127.0.0.1:8080 --token-file TOKEN --duration 0 \
    --write-url http://127.0.0.1:18096 --write-concurrency 4 --write-duration 30s
```

## Reading the report

One table per phase: `count` (all finished requests, including errors and conflicts), `errors`, `conflicts`, `qps` (count over the phase length), then P50/P90/P99/max in milliseconds. Percentiles are exact (nearest rank over all samples) and cover successful requests only. Requests cut off when the duration ends or on Ctrl-C are dropped, not counted as errors. `overall qps` sums every row, so in the write phase it includes the `visibility` reads. Up to five distinct error messages are printed under the table.

`--json` writes the same numbers (`read` and `write` objects with `ops[]` rows and `*_ms` fields).

Exit status: 0 on success and on Ctrl-C (the partial result is printed), 1 on operational failure (unreadable token, unreachable service, no notes), 2 on bad usage.

## Caveats

- The tool and the server compete for CPU when run on one machine; keep that in mind for absolute numbers.
- A port-forwarding layer (for example a container runtime's userland proxy) can drop connections under high concurrency and show up as `EOF` errors that the service itself did not produce. Compare against a natively running instance when errors appear.
- Latencies of the write phase are dominated by the service's commit path; run the write load with low concurrency first.
