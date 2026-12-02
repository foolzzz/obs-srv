# Sample vault

This directory is a small, entirely fictional Obsidian-style vault. It exists
so that the automated tests of obs-srv have realistic input: gardening,
cooking and travel notes in English and Chinese.

It covers the spaces the service knows about (`codex-mem/`, `mine/`, `inbox/`,
`generated/` and the vault root) and the many ways a wikilink can be written:
by name, by path, relative, with headings, block ids, aliases, embeds, inside
tables and inside code. Links such as `[[this one]]` are deliberately written
inside code so that they must be ignored.

Nothing here comes from a real vault. Tests that need to write copy this
directory to a temporary location first.
