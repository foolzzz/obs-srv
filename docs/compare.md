# Comparing obs-srv with Obsidian

`tools/compare` checks obs-srv against the Obsidian desktop app on the same vault: link resolution, backlinks, unresolved links, tags, properties, search, orphans, dead ends, aliases, folders, property names, tasks, outlines, word counts, templates and the daily note path. It only reads; it never writes to the vault or to obs-srv. The optional copy checks (rename and the write operations) are the one exception and work on separate copies of the vault (see below).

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
  --spaces codex-mem,mine \
  --queries /path/to/queries.txt
```

| Flag | Meaning |
|---|---|
| `--obs-url`, `--obs-token-file` | obs-srv address and token file (required) |
| `--obsidian-vault` | vault name passed as `vault=` to the Obsidian CLI (required) |
| `--obsidian-bin` | Obsidian CLI binary, default `obsidian` |
| `--spaces` | top-level folders to compare, default `codex-mem,mine`; everything else is reported as scope `other` |
| `--queries` | optional file, one search query per line |
| `--out` | output directory, default `local/compare/<YYYYMMDD-HHMMSS>/` |
| `--obsidian-queries` | optional file of Obsidian search syntax queries, one per line, lines starting with `#` are comments; adds the `search-syntax` category (see below) |
| `--wordcount-sample` | notes to compare word counts for, default 120; every k-th note of the sorted notes in the compared spaces, 0 = all |
| `--rename-check` | number of notes to rename in the rename check, default 0 (off) |
| `--copy-checks` | copy checks to run, comma-separated, default all: `rename`, `prepend`, `append-heading`, `property-set`, `property-remove`, `task`, `daily-append`, `bases`, `search-syntax`. `rename` also needs `--rename-check` > 0 and is skipped with a notice otherwise |
| `--obsidian-copy-vault`, `--copy-obs-url`, `--copy-token-file` | the copies used by the copy checks (required as soon as `--rename-check`, `--copy-checks` or one of these is given) |
| `--keep-fixtures` | keep the `compare-fixtures/` notes on both copies after the copy checks |

The exit code is 0 whenever the comparison ran, even if it found differences. It is non-zero for operational errors (Obsidian not running, obs-srv unreachable, unreadable files).

Besides the calls below, each note in the word count sample costs one `wordcount` call, and `templates`, one `template:read` per template and `daily:path` are called once each.

Obsidian is called once for the export (`eval`, using the embedded `export.js`), once per extra category (`orphans`, `orphans all`, `deadends`, `deadends all`, `aliases verbose`, `folders`, `properties format=json`, `tasks format=json`) and once per search query. Every call is killed after 30 seconds; a call that hangs or fails is listed under "Errors and notices" in the report, leaves that category with zero rows, and does not stop the rest. Only the `eval` export is required for the run to continue.

## Reading the report

The summary table is printed to stdout and written to `report.md`, one row per category and scope (`main` = the compared spaces, `other` = the rest):

| Category | Unit compared |
|---|---|
| `files` | Markdown notes known to each side |
| `links` | each link or embed, matched by source note, line and raw text |
| `backlinks` | each target note: the set of source notes (self links ignored) |
| `unresolved` | each (source note, link text) that does not resolve |
| `tags-per-note` / `tags-per-tag` | tag set of each note / note set of each tag (case-insensitive; Obsidian inline tags plus frontmatter `tags`/`tag`) |
| `properties` | `kind`, `summary`, `aliases`, `tags` of each note (`tags` compares frontmatter tags only; inline tags are covered by `tags-per-note`) |
| `search` | Obsidian hits for queries where Obsidian returned fewer than 30; rate is the coverage by obs-srv's top 30 (ordering information) |
| `search-recall` | Obsidian hits in the compared spaces for queries with at most 200 of them; rate is the recall by obs-srv's top 200 |
| `orphans`, `orphans-all` | each path in either list, compared as a set of paths; `orphans-all` is `orphans all` against obs-srv with `all` (non-markdown files included) |
| `deadends`, `deadends-all` | the same for dead ends |
| `aliases` | each (alias, path) pair of `aliases verbose`; the alias is case-sensitive, the path is not |
| `folders` | each folder; Obsidian's root `/` is dropped; a space's own folder counts as `main` |
| `property-names` | each property name: same if both sides count the same notes. Both sides count the whole vault, so the row is reported under `main` |
| `tasks` | each task matched by (path, line): same status, and the same text after stripping blockquote, indent, list marker and checkbox from Obsidian's text |
| `outline` | each note known to both sides: the sequence of (level, text, line) headings must be equal; Obsidian's 0-based lines are shifted to 1-based |
| `rename` | each source note of a rename check (see below) |
| `wordcount` | each sampled note: `wordcount path=<p>` (lines `words: N`, `characters: M`) against obs-srv's word and character counts; classes `different-words`, `different-characters`, `different` (both) |
| `templates` | each template name, compared as a set (`templates` against obs-srv's template list) |
| `template-read` | each template both sides list: `template:read name=<n> resolve title=Compare` against obs-srv with `resolve` and the same title. If the only differing lines contain an HH:mm time that is the same once masked, the template counts as same (the two reads straddled a minute boundary) and a notice says how many |
| `daily-path` | `daily:path` against the path obs-srv computes for today's date in the tool's local time zone |
| `search-syntax` | one row per scored `--obsidian-queries` query: the set of markdown paths of Obsidian's search against obs-srv's search in mode `obsidian` (see below); only present when the flag is given |
| `copy-<check>` | one row per case of that copy check (see below); only present for the checks that ran |

Link classes: `same`, `different-target`, `only-obsidian-resolves`, `only-obs-srv-resolves` (alias resolution is flagged in the detail), `ambiguous-in-obs-srv` (only alias-only matches with several notes remain ambiguous; it lists Obsidian's choice and its position among obs-srv's candidates). Links that obs-srv resolved by its same-name tie-break (same folder, then fewest path segments, then shorter path, then lexicographic) are classified like any resolved link and additionally counted as `resolved-by-tie-break`. Search queries where Obsidian hits the 30-hit cap are reported in their own section and excluded from the summary, `missing-in-obs-srv` / `missing-in-obsidian` (parser differences, for example fake links in code blocks).

### Search recall

For every query the Obsidian CLI runs with `limit=1000 format=json` and obs-srv with `limit=200` on the same spaces. Recall is the share of Obsidian's hits (restricted to the compared spaces) that are among obs-srv's 200 hits. A query where Obsidian has more than 200 hits in the spaces, or where its raw list reached 1000, is listed in its own table and not scored, because obs-srv returns at most 200. The older table of the top 30 on each side stays in the report as ordering information.

### Search syntax

For every line of `--obsidian-queries` the Obsidian CLI runs `search query=<q> limit=1000 format=json` (non-`.md` paths are dropped) and obs-srv runs a search with `mode: obsidian`, the query unchanged, `limit` 200 and all spaces of the vault. The two sets of paths are compared case-insensitively; order and snippets are ignored. A query is scored (one unit in the summary row `search-syntax`) when Obsidian returns at most 200 markdown paths; it is `same` or `different`, and a `different` query lists the first 20 paths found only by Obsidian and the first 20 found only by obs-srv under "Differences: search-syntax". Queries with more than 200 Obsidian paths are listed in their own table and not scored, because obs-srv returns at most 200 hits. A query that failed on either side is shown in the table with its error and is not scored. `diff.json` has every query under `search_syntax`.

### Property types

Obsidian names types `text`, `multitext`, `number`, `checkbox`, `date`, `datetime`, `aliases`, `tags`, while obs-srv reports the YAML value types it observed. The report lists both side by side; a difference in type is not a mismatch.

### Tasks and aliases

The Obsidian `tasks` text is the whole line. `aliases verbose` prints `alias<TAB>path1, path2` (all paths carrying the alias on one line, split on `, ` and compared as (alias, path) pairs); a line without a TAB is joined with a later line that looks like a path, and lines that cannot be placed are listed under "Unparsed alias lines". obs-srv returns at most 5000 tasks; when it truncates, Obsidian tasks that sort after the last returned one are left out and a notice says so.

### Orphans and dead ends

obs-srv lists markdown notes only. Obsidian 1.15.1's `deadends` ignores its own `all` flag and `orphans` also lists files with other extensions, so before comparing the plain `orphans` and `deadends` categories the non-`.md` paths are dropped from Obsidian's output and the count is given in the notices. This is an intentional difference; the `-all` categories (`orphans-all`, `deadends-all`) are not filtered.

Links written inside YAML properties are listed in their own section; obs-srv does not index them.

`report.md` shows at most 200 differences per category and scope. `diff.json` has every item, the per-query search results and the obs-srv lint counts.

## Copy checks

The copy checks write fictional fixtures into two copies of the vault, perform the same operation through Obsidian and through obs-srv, and compare the resulting files. They write, so both sides must be **separate copies** of the vault, never the vault used for the rest of the run. The tool refuses to start when the copy vault name equals `--obsidian-vault` or the copy URL equals `--obs-url`; those are the only checks it can make, so point the flags at the copies yourself. The checks are selected with `--copy-checks`; all of them except `rename` run by default.

### Setup

Prepare the copies as described under Rename check below (steps 1 to 4); pass `--copy-checks` instead of or in addition to `--rename-check`. The copy's obs-srv must be writable for the `compare-fixtures/` folder and for the daily note folder; with the default spaces the vault root is writable.

### Rename check

Checks that renaming a note rewrites the links in the notes that point at it the same way in Obsidian and in obs-srv. Prepare the copies (also for the other copy checks):

1. Copy the vault directory twice (for example with `cp -a`), once for Obsidian and once for obs-srv. Both copies start identical; if the vault is a git repository, each copy is its own repository.
2. Open the first copy in Obsidian as a second vault with a different name and enable its command line interface.
3. Run a second obs-srv instance on the other copy, with its own address and token, writable (`OBS_READONLY` unset) and with the spaces of the compared notes writable. The tool passes the `allow_mine` flag, so the `mine` space is covered.
4. Pass the names and the token file:

```sh
go run ./tools/compare ... \
  --rename-check 5 \
  --obsidian-copy-vault MyVaultCopy \
  --copy-obs-url http://127.0.0.1:8081 \
  --copy-token-file /path/to/copy-token
```

Instead of `--rename-check` you can pass `--copy-checks prepend,task,...` to run other copy checks only.

Procedure: the copy's obs-srv is read to find notes in the compared spaces that have at least two distinct backlink sources. The candidates are sorted by path and every k-th is taken (k = candidates / N), so repeated runs on the same copy pick the same notes. For each picked note the backlink sources are recorded, then the note is renamed to `<name>-renamed.md` in the same folder: in Obsidian with `move path=<old> to=<new>` on the copy vault and in obs-srv with an `mv` operation (after reading the note's hash). After a short wait every recorded source note is read from both copies (`read path=<p>` and obs-srv `read`) and compared byte for byte, ignoring trailing newlines. Differing notes are shown with a short unified diff in `report.md` and in `diff.json`. If either rename fails the two copies no longer match, so the check stops and says so in the report; throw the copies away afterwards, they have been modified.

### Fixtures and comparison

Every check writes notes under `compare-fixtures/<check>/` into both copies: in Obsidian with `create path=<p> content=<text> overwrite` (real line breaks are sent as the two characters `\n`, tabs as `\t`, backslashes as `\\`), in obs-srv with a `write` op (replacing a leftover note from an earlier run). Each case has its own fixture note. The same operation is performed on both sides; after one second (per check) every note is read back (`read path=<p>` and obs-srv `read`) and compared byte for byte, normalizing only a single trailing line break on each side. The report lists one row per case under `copy-<check>` with a short unified diff for differences; a case where either side failed is class `error` with both messages. The checks:

| Check | Obsidian command | obs-srv op | Cases |
|---|---|---|---|
| `prepend` | `prepend path content [heading]` | `prepend` (`text`, `heading`) | with and without frontmatter, multi-line text, heading at level 2 (with and without frontmatter) |
| `append-heading` | `append path content heading` | `append` with `heading` | section followed by another section, last section with trailing blank lines, several blank lines before the next section, section with a subsection, no blank line before the next section |
| `property-set` | `property:set path name value type` | `prop_set` (checkbox as bool, number as JSON number, list split on `, `) | new key, replace scalar, replace flow list, replace block list, note without frontmatter, value needing quotes (`a: b`), new list, checkbox |
| `property-remove` | `property:remove path name` | `prop_rm` | middle key, only key, block list key |
| `task` | `task path line done`, `todo`, `status=/` | `task` with status `x`, space, `/` | `- [ ]`, `* [x]`, `1. [ ]` and a blockquoted task |
| `daily-append` | `daily:append content` | `daily` for today, `write` of its template if the note is missing, then `append` | today's daily note on both copies, starting from no note (an existing one is deleted first); lines differing only in an HH:mm time count as same |
| `bases` | `base:query path view format=json` | `bases/query` | four notes and two `.base` files from `tools/compare/testdata/bases/` written to `compare-fixtures/bases/`; every view of both bases (`All`, `Books`, `Todo`, `Cols`) |

For `bases` the Obsidian output is a JSON array of row objects (or an object with `rows`, `results` or `data`) whose values are strings or null. Rows are compared in order: the `path` value, then every other key and value, where a null value and a missing key count as equal. obs-srv's cells are rendered the same way (lists joined with `, `).

For `search-syntax` the check writes five small notes into `compare-fixtures/search-syntax/` (the definitions are in `tools/compare/testdata/search_syntax.txt`), waits two seconds for Obsidian to index them and runs 23 queries covering terms, `file:`, `content:`, phrases, `OR`, negation, groups, `tag:`, `line:`, `block:`, `section:`, `task:`, `task-todo:`, `task-done:`, properties (`[status]`, `[status:done]`, `[price:5]`), a regular expression and `match-case:`, plus `path:compare-fixtures/search-syntax`, which must return all five notes. Each query runs as `search query=<q> limit=1000 format=json` on the copy vault and as an obs-srv search (mode `obsidian`, limit 200) on the copy, restricted to the space that holds the fixtures. Results are cut to paths under the fixture folder and compared as sets of file names; a difference lists the names found by one side only. The check does not know the expected answer: it records where the two sides disagree. A notice is added when Obsidian returned 1000 paths for a query, because the fixtures may then be cut off.

`daily-append` and the fixtures are removed at the end, on both copies (`delete path=<p> permanent` in Obsidian, `rm` with `force` in obs-srv), unless `--keep-fixtures` is given. The empty `compare-fixtures/` folder stays. If a deletion fails the notice lists the paths.

## Intentional differences from Obsidian

These differences are deliberate and are expected to show up as mismatches in a comparison report (observed against Obsidian 1.15.1).

1. **orphans / deadends.** Without `all`, obs-srv lists markdown notes only; Obsidian also lists attachments in `orphans`.
2. **append.** obs-srv appends on a new line and keeps a trailing newline. Obsidian always inserts `"\n" + text` and leaves no trailing newline: `""` + `X` gives `"\nX"`, `"a"` + `X` gives `"a\nX"`, and `"a\n"` + `X` gives `"a\n\nX"`, which splits a list with a blank line. `daily:append` inherits this.
3. **task.** obs-srv also updates tasks inside a blockquote. Obsidian lists them in `tasks`, but its `task ... done` leaves them unchanged.
4. **prop_set list style.** An existing list keeps its current style (block or flow), and no other key is ever reformatted. Obsidian rewrites the list, and possibly other keys, in block style. A new list is written in block style unless the frontmatter already has a flow-style list.
5. **file.ctime.** The index keeps no creation time, so `file.ctime` falls back to the modification time.

## Where output goes

Reports contain vault paths and link text. They are written only to `--out`, which defaults to `local/compare/...`; `/local/` is git-ignored. Do not commit or share them.
