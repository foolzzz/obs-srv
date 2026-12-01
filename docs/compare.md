# Comparing obs-srv with Obsidian

`tools/compare` checks obs-srv against the Obsidian desktop app on the same vault: link resolution, backlinks, unresolved links, tags, properties, search, orphans, dead ends, aliases, folders, property names, tasks and outlines. It only reads; it never writes to the vault or to obs-srv. The optional rename check is the one exception and works on separate copies of the vault (see below).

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
| `--rename-check` | number of notes to rename in the rename check, default 0 (off) |
| `--obsidian-copy-vault`, `--copy-obs-url`, `--copy-token-file` | the copies used by the rename check (required with `--rename-check`) |

The exit code is 0 whenever the comparison ran, even if it found differences. It is non-zero for operational errors (Obsidian not running, obs-srv unreachable, unreadable files).

Obsidian is called once for the export (`eval`, using the embedded `export.js`), once per extra category (`orphans`, `orphans all`, `deadends`, `deadends all`, `aliases verbose`, `folders`, `properties format=json`, `tasks format=json`) and once per search query. Every call is killed after 30 seconds; a call that hangs or fails is listed under "Errors and notices" in the report, leaves that category with zero rows, and does not stop the rest. Only the `eval` export is required for the run to continue.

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
| `search` | Obsidian hits for queries where Obsidian returned fewer than 30; rate is the coverage by obs-srv's top 30 (ordering information) |
| `search-recall` | Obsidian hits in the compared zones for queries with at most 200 of them; rate is the recall by obs-srv's top 200 |
| `orphans`, `orphans-all` | each path in either list, compared as a set of paths; `orphans-all` is `orphans all` against obs-srv with `all` (non-markdown files included) |
| `deadends`, `deadends-all` | the same for dead ends |
| `aliases` | each (alias, path) pair of `aliases verbose`; the alias is case-sensitive, the path is not |
| `folders` | each folder; Obsidian's root `/` is dropped; a zone's own folder counts as `main` |
| `property-names` | each property name: same if both sides count the same notes. Both sides count the whole vault, so the row is reported under `main` |
| `tasks` | each task matched by (path, line): same status, and the same text after stripping blockquote, indent, list marker and checkbox from Obsidian's text |
| `outline` | each note known to both sides: the sequence of (level, text, line) headings must be equal; Obsidian's 0-based lines are shifted to 1-based |
| `rename` | each source note of a rename check (see below) |

Link classes: `same`, `different-target`, `only-obsidian-resolves`, `only-obs-srv-resolves` (alias resolution is flagged in the detail), `ambiguous-in-obs-srv` (only alias-only matches with several notes remain ambiguous; it lists Obsidian's choice and its position among obs-srv's candidates). Links that obs-srv resolved by its same-name tie-break (same folder, then fewest path segments, then shorter path, then lexicographic) are classified like any resolved link and additionally counted as `resolved-by-tie-break`. Search queries where Obsidian hits the 30-hit cap are reported in their own section and excluded from the summary, `missing-in-obs-srv` / `missing-in-obsidian` (parser differences, for example fake links in code blocks).

### Search recall

For every query the Obsidian CLI runs with `limit=1000 format=json` and obs-srv with `limit=200` on the same zones. Recall is the share of Obsidian's hits (restricted to the compared zones) that are among obs-srv's 200 hits. A query where Obsidian has more than 200 hits in the zones, or where its raw list reached 1000, is listed in its own table and not scored, because obs-srv returns at most 200. The older table of the top 30 on each side stays in the report as ordering information.

### Property types

Obsidian names types `text`, `multitext`, `number`, `checkbox`, `date`, `datetime`, `aliases`, `tags`, while obs-srv reports the YAML value types it observed. The report lists both side by side; a difference in type is not a mismatch.

### Tasks and aliases

The Obsidian `tasks` text is the whole line. `aliases verbose` prints `alias<TAB>path1, path2` (all paths carrying the alias on one line, split on `, ` and compared as (alias, path) pairs); a line without a TAB is joined with a later line that looks like a path, and lines that cannot be placed are listed under "Unparsed alias lines". obs-srv returns at most 5000 tasks; when it truncates, Obsidian tasks that sort after the last returned one are left out and a notice says so.

### Orphans and dead ends

obs-srv lists markdown notes only. Obsidian 1.15.1's `deadends` ignores its own `all` flag and `orphans` also lists files with other extensions, so before comparing the plain `orphans` and `deadends` categories the non-`.md` paths are dropped from Obsidian's output and the count is given in the notices. This is an intentional difference; the `-all` categories (`orphans-all`, `deadends-all`) are not filtered.

Links written inside YAML properties are listed in their own section; obs-srv does not index them.

`report.md` shows at most 200 differences per category and scope. `diff.json` has every item, the per-query search results and the obs-srv lint counts.

## Rename check

Checks that renaming a note rewrites the links in the notes that point at it the same way in Obsidian and in obs-srv. It writes, so both sides must be **separate copies** of the vault, never the vault used for the rest of the run. The tool refuses to start when the copy vault name equals `--obsidian-vault` or the copy URL equals `--obs-url`; those are the only checks it can make, so point the flags at the copies yourself.

Prepare the copies:

1. Copy the vault directory twice (for example with `cp -a`), once for Obsidian and once for obs-srv. Both copies start identical; if the vault is a git repository, each copy is its own repository.
2. Open the first copy in Obsidian as a second vault with a different name and enable its command line interface.
3. Run a second obs-srv instance on the other copy, with its own address and token, writable (`OBS_READONLY` unset) and with the zones of the compared notes writable. The tool passes the `allow_mine` flag, so the `mine` zone is covered.
4. Pass the names and the token file:

```sh
go run ./tools/compare ... \
  --rename-check 5 \
  --obsidian-copy-vault MyVaultCopy \
  --copy-obs-url http://127.0.0.1:8081 \
  --copy-token-file /path/to/copy-token
```

Procedure: the copy's obs-srv is read to find notes in the compared zones that have at least two distinct backlink sources. The candidates are sorted by path and every k-th is taken (k = candidates / N), so repeated runs on the same copy pick the same notes. For each picked note the backlink sources are recorded, then the note is renamed to `<name>-renamed.md` in the same folder: in Obsidian with `move path=<old> to=<new>` on the copy vault and in obs-srv with an `mv` operation (after reading the note's hash). After a short wait every recorded source note is read from both copies (`read path=<p>` and obs-srv `read`) and compared byte for byte, ignoring trailing newlines. Differing notes are shown with a short unified diff in `report.md` and in `diff.json`. If either rename fails the two copies no longer match, so the check stops and says so in the report; throw the copies away afterwards, they have been modified.

## Where output goes

Reports contain vault paths and link text. They are written only to `--out`, which defaults to `local/compare/...`; `/local/` is git-ignored. Do not commit or share them.
