---
kind: reference
summary: Fake links inside code must be ignored.
---
# Code samples

Real link first: [[soil]].

```md
Not a link: [[fake-in-fence]]
# Not a heading
#nottag
```

    indented [[fake-in-indent]]

Inline `[[fake-in-span]]` is code, but `x`[[pasta]] is a link right after a span.

~~~
[[fake-in-tilde]]
~~~

Trailing: [[sourdough]]
