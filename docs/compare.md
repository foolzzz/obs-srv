# Comparing obs-srv with Obsidian

`tools/compare` checks obs-srv against the Obsidian desktop app on the same vault: link resolution, backlinks, unresolved links, tags, properties and search. It only reads; it never writes to the vault or to obs-srv.

## Prerequisites

- Obsidian desktop is running with the vault open, and its command line interface is enabled so that `obsidian vault=<NAME> eval ...` works.
- obs-srv runs against the same directory in read-only mode: `OBS_READONLY=true`, with the vault mounted read-only. Use a copy of the vault if you want to be extra careful.
- A file holding a bearer token that obs-srv accepts.
- Wait until both sides have finished indexing before you start.

## Run

```sh
go run ./tools/compare \
  --obs-url http://127.0.0.1:8080 \
  --obs-token-file /path/to/token \
  --obsidian-vault MyVault \
  --zones codex-mem,mine \
  --queries /path/to/queries.txt
```

| Flag | Meaning |
|---|---|
| `--obs-url`, `--obs-token-file` | obs-srv address and token file (required) |
| `--obsidian-vault` | vault name passed as `vault=` to the Obsidian CLI (required) |
| `--obsidian-bin` | Obsidian CLI binary, default `obsidian` |
| `--zones` | top-level folders to compare, default `codex-mem,mine`; everything else is reported as scope `other` |
| `--queries` | optional file, one search query per line |
| `--out` | output directory, default `local/compare/<YYYYMMDD-HHMMSS>/` |

The exit code is 0 whenever the comparison ran, even if it found differences. It is non-zero for operational errors (Obsidian not running, obs-srv unreachable, unreadable files).

Obsidian is called once for the export (`eval`, using the embedded `export.js`) and once per search query.

## Reading the report

The summary table is printed to stdout and written to `report.md`, one row per category and scope (`main` = the compared zones, `other` = the rest):

| Category | Unit compared |
|---|---|
| `files` | Markdown notes known to each side |
| `links` | each link or embed, matched by source note, line and raw text |
| `backlinks` | each target note: the set of source notes (self links ignored) |
| `unresolved` | each (source note, link text) that does not resolve |
| `tags-per-note` / `tags-per-tag` | tag set of each note / note set of each tag (case-insensitive; Obsidian inline tags plus frontmatter `tags`/`tag`) |
| `properties` | `kind`, `summary`, `aliases`, `tags` of each note (`tags` compares frontmatter tags only; inline tags are covered by `tags-per-note`) |
| `search` | Obsidian hits for queries where Obsidian returned fewer than 30; rate is the coverage by obs-srv |

Link classes: `same`, `different-target`, `only-obsidian-resolves`, `only-obs-srv-resolves` (alias resolution is flagged in the detail), `ambiguous-in-obs-srv` (only alias-only matches with several notes remain ambiguous; it lists Obsidian's choice and its position among obs-srv's candidates). Links that obs-srv resolved by its same-name tie-break (same folder, then fewest path segments, then shorter path, then lexicographic) are classified like any resolved link and additionally counted as `resolved-by-tie-break`. Search queries where Obsidian hits the 30-hit cap are reported in their own section and excluded from the summary, `missing-in-obs-srv` / `missing-in-obsidian` (parser differences, for example fake links in code blocks).

Links written inside YAML properties are listed in their own section; obs-srv does not index them.

`report.md` shows at most 200 differences per category and scope. `diff.json` has every item, the per-query search results and the obs-srv lint counts.

## Where output goes

Reports contain vault paths and link text. They are written only to `--out`, which defaults to `local/compare/...`; `/local/` is git-ignored. Do not commit or share them.
