(function () {
  var cache = app.metadataCache;
  var out = { files: [], markdown: [], notes: {}, resolved: cache.resolvedLinks || {}, unresolved: cache.unresolvedLinks || {} };
  app.vault.getFiles().forEach(function (f) { out.files.push(f.path); });
  function mapLinks(list, f) {
    return (list || []).map(function (l) {
      var dest = cache.getFirstLinkpathDest(String(l.link).split('#')[0], f.path);
      return {
        link: l.link,
        original: l.original,
        displayText: l.displayText,
        line: l.position.start.line,
        offset: l.position.start.offset,
        dest: dest ? dest.path : null
      };
    });
  }
  app.vault.getMarkdownFiles().forEach(function (f) {
    var c = cache.getFileCache(f) || {};
    out.markdown.push(f.path);
    out.notes[f.path] = {
      links: mapLinks(c.links, f),
      embeds: mapLinks(c.embeds, f),
      frontmatterLinks: (c.frontmatterLinks || []).map(function (l) {
        var dest = cache.getFirstLinkpathDest(String(l.link).split('#')[0], f.path);
        return { key: l.key, link: l.link, original: l.original, displayText: l.displayText, dest: dest ? dest.path : null };
      }),
      frontmatter: c.frontmatter || null,
      tags: (c.tags || []).map(function (t) { return t.tag; }),
      headings: (c.headings || []).map(function (h) {
        return { level: h.level, heading: h.heading, line: h.position.start.line };
      })
    };
  });
  return JSON.stringify(out);
})()
