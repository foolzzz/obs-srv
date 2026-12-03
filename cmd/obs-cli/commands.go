package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/foolzzz/obs-srv/pkg/api"
)

type runFunc = func(ctx context.Context, c *runCtx, args []string) error

var commands = []command{
	{name: "login", usage: "login [--profile NAME] [--url URL] [--api-key-stdin]", help: "Ask for the server URL and API key, check them with the server and save them to the config file. With --url and --api-key-stdin nothing is asked and the key is read from stdin. The key is never taken from an argument.", setup: setupLogin, local: true},
	{name: "logout", usage: "logout [--profile NAME]", help: "Remove a config entry, and the key file of an entry made by an earlier version (only a .key file inside the obs-cli config directory).", setup: setupLogout, local: true},
	{name: "status", usage: "status", help: "Show server version, note counts and the authenticated caller.", setup: setupStatus},
	{name: "whoami", usage: "whoami", help: "Show the user and key in use, its expiry and the vaults it can use, with what each vault is for.", setup: setupWhoami},
	{name: "search", usage: "search <query...> [--obsidian] [--limit N] [--space S]... [--tag T]... [--where k=v]...", help: "Keyword search. Words are matched as case-insensitive substrings; more matched words rank higher. With --obsidian the query uses Obsidian search syntax (operators, \"phrases\", OR, -negation, (groups), /regex/); results are sorted by path.", setup: setupSearch},
	{name: "grep", usage: "grep <pattern> [-i] [--space S]... [--glob G] [--context N] [--limit N]", help: "Regular-expression (RE2) search over lines.", setup: setupGrep},
	{name: "ls", usage: "ls [glob] [--space S]...", help: "List files, optionally filtered by a doublestar glob.", setup: setupLs},
	{name: "read", usage: "read <path-or-link>... [--from NOTE] [--lines a-b] [--heading H]", help: "Read notes. The output header carries the sha256 needed for later edits.", setup: setupRead},
	{name: "backlinks", usage: "backlinks <path>", help: "List links pointing at a note.", setup: setupLinks(false)},
	{name: "outlinks", usage: "outlinks <path>", help: "List links found in a note, with their resolution.", setup: setupLinks(true)},
	{name: "resolve", usage: "resolve <link> [--from NOTE]", help: "Resolve link text to a note and list candidates.", setup: setupResolve},
	{name: "tags", usage: "tags [--space S]...", help: "List tags with counts.", setup: setupTags},
	{name: "lint", usage: "lint [--space S]...", help: "Vault health check.", setup: setupLint},
	{name: "write", usage: "write <path> (--file F | stdin) [--sha S | --new] -m reason [--allow-mine]", help: "Write a whole file. Use --new for a file that must not exist yet, --sha for overwriting.", setup: setupWrite},
	{name: "edit", usage: "edit <path> --sha S (--old T --new T | --old-file F --new-file F) -m reason [--allow-mine]", help: "Replace a text that occurs exactly once.", setup: setupEdit},
	{name: "append", usage: "append <path> (--text T | --file F | stdin) [--heading H] -m reason [--allow-mine]", help: "Append to the end of the file or of a heading's section.", setup: setupAppend},
	{name: "mv", usage: "mv <from> <to> --sha S -m reason [--allow-mine]", help: "Move or rename a note; links to it are rewritten.", setup: setupMv},
	{name: "rm", usage: "rm <path> --sha S [--force] -m reason [--allow-mine]", help: "Delete a file. Refused when notes link to it, unless --force.", setup: setupRm},
	{name: "apply", usage: "apply <file.json|-> [-m reason] [--allow-mine]", help: "Apply several operations as one commit. The file holds an ApplyRequest or {\"ops\":[...]}.", setup: setupApply},
	{name: "outline", usage: "outline <path-or-link> [--from NOTE]", help: "Show a note's headings with levels and line numbers.", setup: setupOutline},
	{name: "aliases", usage: "aliases [--space S]...", help: "List frontmatter aliases and the notes they belong to.", setup: setupAliases},
	{name: "orphans", usage: "orphans [--space S]... [--all]", help: "List files no note links to (--all includes attachments).", setup: setupOrphans},
	{name: "deadends", usage: "deadends [--space S]... [--all]", help: "List notes that link to nothing.", setup: setupDeadends},
	{name: "folders", usage: "folders [prefix] [--space S]...", help: "List folders with file and note counts.", setup: setupFolders},
	{name: "properties", usage: "properties [--space S]... [--name P]", help: "List frontmatter properties with counts and types; --name also lists each note's value.", setup: setupProperties},
	{name: "property:set", usage: "property:set <path> <name> <value> --sha S [--type text|number|boolean|list] -m reason [--allow-mine]", help: "Set a frontmatter property (creates the frontmatter if needed).", setup: setupPropertySet},
	{name: "property:remove", usage: "property:remove <path> <name> --sha S -m reason [--allow-mine]", help: "Remove a frontmatter property.", setup: setupPropertyRemove},
	{name: "tasks", usage: "tasks [--space S]... [--glob G] [--todo | --done] [--limit N]", help: "List checkbox tasks with path, line and status.", setup: setupTasks},
	{name: "task", usage: "task <path> --line N (--done | --todo | --status C) --sha S -m reason [--allow-mine]", help: "Change the status of the task on a given line.", setup: setupTask},
	{name: "history", usage: "history <path> [--limit N]", help: "List the git commits that touched a file, newest first.", setup: setupHistory},
	{name: "history:read", usage: "history:read <path> <commit>", help: "Print a file's content at a commit.", setup: setupHistoryRead},
	{name: "history:diff", usage: "history:diff <path> <from> [to]", help: "Unified diff of a file between two commits, or a commit and the current content.", setup: setupHistoryDiff},
	{name: "restore", usage: "restore <path> <commit> --sha S -m reason [--allow-mine]", help: "Restore a file to its content at a commit (a new commit; history is kept).", setup: setupRestore},
	{name: "prepend", usage: "prepend <path> (--text T | --file F | stdin) [--heading H] -m reason [--allow-mine]", help: "Insert at the start of the body (after frontmatter) or right after a heading line.", setup: setupPrepend},
	{name: "wordcount", usage: "wordcount <path-or-link> [--words | --characters]", help: "Word and character counts, counted the way Obsidian does.", setup: setupWordCount},
	{name: "templates", usage: "templates", help: "List templates from the vault's templates folder.", setup: setupTemplates},
	{name: "template:read", usage: "template:read <name> [--resolve] [--title T] [--date D]", help: "Print a template, optionally with {{title}}, {{date}}, {{time}} resolved.", setup: setupTemplateRead},
	{name: "create", usage: "create <path> --template NAME [--title T] -m reason [--allow-mine]", help: "Create a new note from a template (variables resolved; title defaults to the file name).", setup: setupCreate},
	{name: "daily:path", usage: "daily:path [--date YYYY-MM-DD]", help: "Path of the daily note (today by default, in your local time zone).", setup: setupDailyPath},
	{name: "daily:read", usage: "daily:read [--date YYYY-MM-DD]", help: "Print the daily note.", setup: setupDailyRead},
	{name: "daily:append", usage: "daily:append (--text T | --file F | stdin) [--heading H] [--date D] -m reason", help: "Append to the daily note, creating it from its template first if needed (one commit).", setup: setupDailyAppend},
	{name: "daily:prepend", usage: "daily:prepend (--text T | --file F | stdin) [--heading H] [--date D] -m reason", help: "Prepend to the daily note, creating it from its template first if needed (one commit).", setup: setupDailyPrepend},
	{name: "bases", usage: "bases", help: "List .base files.", setup: setupBases},
	{name: "base:views", usage: "base:views <path>", help: "List the views of a .base file.", setup: setupBaseViews},
	{name: "base:query", usage: "base:query <path> [--view V] [--format table|tsv|paths]", help: "Evaluate a view of a .base file.", setup: setupBaseQuery},
}

func findCommand(name string) *command {
	for i := range commands {
		if commands[i].name == name {
			return &commands[i]
		}
	}
	return nil
}

func topUsage() string {
	var b strings.Builder
	b.WriteString("usage: obs-cli [--profile NAME] [--vault NAME] [--json] [--url URL] [--api-key KEY] <command> [args]\n\ncommands:\n")
	for _, c := range commands {
		fmt.Fprintf(&b, "  %s\n", c.usage)
	}
	b.WriteString("\nServer administration (vaults, users, API keys; needs an admin key, see obs-cli admin help):\n")
	b.WriteString(adminUsageLines())
	b.WriteString("\nConnection: --url/--api-key, else OBS_URL/OBS_API_KEY, else ~/.config/obs-cli/config.yaml (--profile, else OBS_PROFILE, picks an entry; it beats OBS_URL/OBS_API_KEY).\n")
	b.WriteString("Vault: --vault, else OBS_VAULT, else the config entry's vault. Needed when the key is bound to several vaults (see whoami).\n")
	b.WriteString("Exit codes: 0 ok, 1 error, 2 usage or vault_required, 3 conflict (re-read and retry), 4 not found.\n")
	return b.String()
}

// printJSON writes v as indented JSON.
func printJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

func needArgs(args []string, min, max int, what string) error {
	if len(args) < min || (max >= 0 && len(args) > max) {
		return usageErrorf("expected %s", what)
	}
	return nil
}

// ---- read-only commands ----

func setupStatus(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 0, 0, "no arguments"); err != nil {
			return err
		}
		resp, err := c.client.Status(ctx)
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		fmt.Fprint(c.out, formatStatus(resp))
		return nil
	}
}

func setupWhoami(fs *flag.FlagSet) runFunc {
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 0, 0, "no arguments"); err != nil {
			return err
		}
		resp, err := c.client.Whoami(ctx)
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		fmt.Fprint(c.out, formatWhoami(resp))
		return nil
	}
}

func setupSearch(fs *flag.FlagSet) runFunc {
	limit := fs.Int("limit", 0, "max hits (default 10, max 30)")
	var spaces, tags, where stringList
	fs.Var(&spaces, "space", "restrict to a space (repeatable)")
	fs.Var(&tags, "tag", "require a tag (repeatable)")
	fs.Var(&where, "where", "frontmatter field equals value, k=v (repeatable)")
	obsidian := fs.Bool("obsidian", false, "interpret the query as Obsidian search syntax")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 1, -1, "a query"); err != nil {
			return err
		}
		req := api.SearchRequest{Query: strings.Join(args, " "), Limit: *limit, Spaces: spaces, Tags: tags}
		if *obsidian {
			req.Mode = api.SearchObsidian
		}
		if len(where) > 0 {
			req.Where = map[string]string{}
			for _, kv := range where {
				k, v, ok := strings.Cut(kv, "=")
				if !ok || k == "" {
					return usageErrorf("--where wants key=value, got %q", kv)
				}
				req.Where[k] = v
			}
		}
		resp, err := c.client.Search(ctx, req)
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		fmt.Fprint(c.out, formatSearch(resp))
		return nil
	}
}

func setupGrep(fs *flag.FlagSet) runFunc {
	ic := fs.Bool("i", false, "ignore case")
	glob := fs.String("glob", "", "only files matching this path glob")
	ctxLines := fs.Int("context", 0, "lines of context (max 10)")
	limit := fs.Int("limit", 0, "max matches")
	var spaces stringList
	fs.Var(&spaces, "space", "restrict to a space (repeatable)")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 1, 1, "one pattern"); err != nil {
			return err
		}
		resp, err := c.client.Grep(ctx, api.GrepRequest{
			Pattern: args[0], IgnoreCase: *ic, Spaces: spaces, PathGlob: *glob, Context: *ctxLines, Limit: *limit,
		})
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		fmt.Fprint(c.out, formatGrep(resp))
		return nil
	}
}

func setupLs(fs *flag.FlagSet) runFunc {
	var spaces stringList
	fs.Var(&spaces, "space", "restrict to a space (repeatable)")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 0, 1, "at most one glob"); err != nil {
			return err
		}
		req := api.LsRequest{Spaces: spaces}
		if len(args) == 1 {
			req.Glob = args[0]
		}
		resp, err := c.client.Ls(ctx, req)
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		fmt.Fprint(c.out, formatLs(resp))
		return nil
	}
}

func setupRead(fs *flag.FlagSet) runFunc {
	from := fs.String("from", "", "source note for resolving link texts")
	lines := fs.String("lines", "", "line range a-b, a- or -b")
	heading := fs.String("heading", "", "read only this heading's section")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 1, -1, "at least one path"); err != nil {
			return err
		}
		resp, err := c.client.Read(ctx, api.ReadRequest{Paths: args, From: *from, Lines: *lines, Heading: *heading})
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		fmt.Fprint(c.out, formatRead(resp))
		return nil
	}
}

func setupLinks(outgoing bool) func(fs *flag.FlagSet) runFunc {
	return func(fs *flag.FlagSet) runFunc {
		return func(ctx context.Context, c *runCtx, args []string) error {
			if err := needArgs(args, 1, 1, "one path"); err != nil {
				return err
			}
			req := api.LinksRequest{Path: args[0]}
			var resp api.LinksResponse
			var err error
			if outgoing {
				resp, err = c.client.Outlinks(ctx, req)
			} else {
				resp, err = c.client.Backlinks(ctx, req)
			}
			if err != nil {
				return err
			}
			if c.json {
				return printJSON(c.out, resp)
			}
			fmt.Fprint(c.out, formatLinks(resp, outgoing))
			return nil
		}
	}
}

func setupResolve(fs *flag.FlagSet) runFunc {
	from := fs.String("from", "", "source note the link is written in")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 1, 1, "one link"); err != nil {
			return err
		}
		resp, err := c.client.Resolve(ctx, api.ResolveRequest{Link: args[0], From: *from})
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		fmt.Fprint(c.out, formatResolve(resp))
		return nil
	}
}

func setupTags(fs *flag.FlagSet) runFunc {
	var spaces stringList
	fs.Var(&spaces, "space", "restrict to a space (repeatable)")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 0, 0, "no arguments"); err != nil {
			return err
		}
		resp, err := c.client.Tags(ctx, api.TagsRequest{Spaces: spaces})
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		fmt.Fprint(c.out, formatTags(resp))
		return nil
	}
}

func setupLint(fs *flag.FlagSet) runFunc {
	var spaces stringList
	fs.Var(&spaces, "space", "restrict to a space (repeatable)")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 0, 0, "no arguments"); err != nil {
			return err
		}
		resp, err := c.client.Lint(ctx, api.LintRequest{Spaces: spaces})
		if err != nil {
			return err
		}
		if c.json {
			return printJSON(c.out, resp)
		}
		fmt.Fprint(c.out, formatLint(resp))
		return nil
	}
}

// ---- write commands ----

// writeFlags are shared by every command that ends in an apply call.
type writeFlags struct {
	reason    *string
	allowMine *bool
}

func addWriteFlags(fs *flag.FlagSet) *writeFlags {
	return &writeFlags{
		reason:    fs.String("m", "", "reason (commit message), required"),
		allowMine: fs.Bool("allow-mine", false, "allow writing the personal (mine) space"),
	}
}

func (w *writeFlags) request(ops ...api.Op) (api.ApplyRequest, error) {
	reason := strings.TrimSpace(*w.reason)
	if reason == "" {
		return api.ApplyRequest{}, usageErrorf("-m <reason> is required")
	}
	req := api.ApplyRequest{Ops: ops, Reason: reason}
	if *w.allowMine {
		req.Flags = map[string]bool{"allow_mine": true}
	}
	return req, nil
}

func visited(fs *flag.FlagSet, name string) bool {
	found := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			found = true
		}
	})
	return found
}

func commitApply(ctx context.Context, c *runCtx, req api.ApplyRequest) error {
	resp, err := c.client.Apply(ctx, req)
	if err != nil {
		return err
	}
	if c.json {
		return printJSON(c.out, resp)
	}
	fmt.Fprint(c.out, formatApply(resp))
	return nil
}

// readInput returns the content of file, or of stdin when file is empty.
func (e *env) readInput(file string) (string, error) {
	var data []byte
	var err error
	if file == "" || file == "-" {
		data, err = io.ReadAll(e.stdin)
	} else {
		data, err = os.ReadFile(file)
	}
	if err != nil {
		return "", fmt.Errorf("read input: %w", err)
	}
	return string(data), nil
}

func setupWrite(fs *flag.FlagSet) runFunc {
	wf := addWriteFlags(fs)
	file := fs.String("file", "", "read content from this file (default: stdin)")
	sha := fs.String("sha", "", "sha256 of the file you last read (overwrite)")
	isNew := fs.Bool("new", false, "the file must not exist yet")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 1, 1, "one path"); err != nil {
			return err
		}
		if *isNew && *sha != "" {
			return usageErrorf("--new and --sha are mutually exclusive")
		}
		op := api.Op{Op: api.OpWrite, Path: args[0]}
		switch {
		case *isNew:
			empty := ""
			op.SHA256 = &empty
		case *sha != "":
			op.SHA256 = sha
		}
		req, err := wf.request(op)
		if err != nil {
			return err
		}
		content, err := c.env.readInput(*file)
		if err != nil {
			return err
		}
		req.Ops[0].Content = content
		return commitApply(ctx, c, req)
	}
}

func setupEdit(fs *flag.FlagSet) runFunc {
	wf := addWriteFlags(fs)
	sha := fs.String("sha", "", "sha256 of the file you last read (required)")
	oldText := fs.String("old", "", "text to replace")
	newText := fs.String("new", "", "replacement text")
	oldFile := fs.String("old-file", "", "read the text to replace from this file")
	newFile := fs.String("new-file", "", "read the replacement from this file")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 1, 1, "one path"); err != nil {
			return err
		}
		if *sha == "" {
			return usageErrorf("--sha is required")
		}
		var oldV, newV string
		switch {
		case *oldFile != "" && !visited(fs, "old"):
			b, err := os.ReadFile(*oldFile)
			if err != nil {
				return fmt.Errorf("read --old-file: %w", err)
			}
			oldV = string(b)
		case visited(fs, "old") && *oldFile == "":
			oldV = *oldText
		default:
			return usageErrorf("give exactly one of --old or --old-file")
		}
		switch {
		case *newFile != "" && !visited(fs, "new"):
			b, err := os.ReadFile(*newFile)
			if err != nil {
				return fmt.Errorf("read --new-file: %w", err)
			}
			newV = string(b)
		case visited(fs, "new") && *newFile == "":
			newV = *newText
		default:
			return usageErrorf("give exactly one of --new or --new-file")
		}
		if oldV == "" {
			return usageErrorf("the text to replace must not be empty")
		}
		req, err := wf.request(api.Op{Op: api.OpEdit, Path: args[0], SHA256: sha, Old: oldV, New: newV})
		if err != nil {
			return err
		}
		return commitApply(ctx, c, req)
	}
}

func setupAppend(fs *flag.FlagSet) runFunc {
	wf := addWriteFlags(fs)
	text := fs.String("text", "", "text to append")
	file := fs.String("file", "", "read the text from this file (default: stdin)")
	heading := fs.String("heading", "", "append at the end of this heading's section")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 1, 1, "one path"); err != nil {
			return err
		}
		if visited(fs, "text") && *file != "" {
			return usageErrorf("--text and --file are mutually exclusive")
		}
		req, err := wf.request(api.Op{Op: api.OpAppend, Path: args[0], Heading: *heading})
		if err != nil {
			return err
		}
		if visited(fs, "text") {
			req.Ops[0].Text = *text
		} else {
			if req.Ops[0].Text, err = c.env.readInput(*file); err != nil {
				return err
			}
		}
		return commitApply(ctx, c, req)
	}
}

func setupMv(fs *flag.FlagSet) runFunc {
	wf := addWriteFlags(fs)
	sha := fs.String("sha", "", "sha256 of the file you last read (required)")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 2, 2, "<from> <to>"); err != nil {
			return err
		}
		if *sha == "" {
			return usageErrorf("--sha is required")
		}
		req, err := wf.request(api.Op{Op: api.OpMove, Path: args[0], To: args[1], SHA256: sha})
		if err != nil {
			return err
		}
		return commitApply(ctx, c, req)
	}
}

func setupRm(fs *flag.FlagSet) runFunc {
	wf := addWriteFlags(fs)
	sha := fs.String("sha", "", "sha256 of the file you last read (required)")
	force := fs.Bool("force", false, "delete even if other notes link to it")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 1, 1, "one path"); err != nil {
			return err
		}
		if *sha == "" {
			return usageErrorf("--sha is required")
		}
		req, err := wf.request(api.Op{Op: api.OpRemove, Path: args[0], SHA256: sha, Force: *force})
		if err != nil {
			return err
		}
		return commitApply(ctx, c, req)
	}
}

func setupApply(fs *flag.FlagSet) runFunc {
	reason := fs.String("m", "", "reason; overrides the file's reason")
	allowMine := fs.Bool("allow-mine", false, "allow writing the personal (mine) space")
	return func(ctx context.Context, c *runCtx, args []string) error {
		if err := needArgs(args, 1, 1, "one JSON file (or - for stdin)"); err != nil {
			return err
		}
		raw, err := c.env.readInput(args[0])
		if err != nil {
			return err
		}
		req, err := parseApplyFile([]byte(raw))
		if err != nil {
			return usageErrorf("%s: %v", args[0], err)
		}
		if r := strings.TrimSpace(*reason); r != "" {
			req.Reason = r
		}
		if strings.TrimSpace(req.Reason) == "" {
			return usageErrorf("no reason: pass -m or set \"reason\" in the file")
		}
		if len(req.Ops) == 0 {
			return usageErrorf("the file has no ops")
		}
		if *allowMine {
			if req.Flags == nil {
				req.Flags = map[string]bool{}
			}
			req.Flags["allow_mine"] = true
		}
		return commitApply(ctx, c, req)
	}
}

// parseApplyFile accepts an ApplyRequest object or a bare array of ops.
func parseApplyFile(raw []byte) (api.ApplyRequest, error) {
	var req api.ApplyRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	trimmed := bytes.TrimSpace(raw)
	if bytes.HasPrefix(trimmed, []byte("[")) {
		if err := dec.Decode(&req.Ops); err != nil {
			return req, fmt.Errorf("invalid ops array: %w", err)
		}
		return req, nil
	}
	if err := dec.Decode(&req); err != nil {
		return req, fmt.Errorf("invalid JSON: %w", err)
	}
	return req, nil
}
