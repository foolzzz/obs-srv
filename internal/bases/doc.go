// Package bases implements a documented subset of Obsidian Bases (.base
// files): the YAML model, a small expression language, and an evaluator that
// turns a view into rows over a set of vault files.
//
// Supported: global and per-view filters (a string expression or nested
// and/or/not), formulas, property display names, view order, sort and limit.
// Ignored without error: groupBy, summaries and any other key a view carries.
// Anything else in an expression (unknown functions, list or object literals,
// regular expressions, arrow functions) is rejected with a message naming the
// construct, so a result is never silently different from what the base says.
//
// Cells are strings as in Obsidian's base:query: shortest-form numbers,
// true/false, dates as YYYY-MM-DD, lists joined with ", ", tags with a leading
// '#'; a missing value or an empty list is null; only markdown notes are candidates. file.tags lists inline tags before frontmatter
// tags. file.ctime falls back to the modification time because the index
// keeps no creation time.
//
// "not" follows Obsidian: it holds when none of its filters hold.
package bases
