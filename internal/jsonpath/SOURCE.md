# Source of this package

A copy of `github.com/PaesslerAG/jsonpath` **v0.1.1** (BSD 3-clause, see
`LICENSE`): the five source files, its tests and its licence. The commit that
added it changed only what this repo's commit hooks change: gofmt comment
layout in three files and the final newline of `LICENSE`.
`git log -p internal/jsonpath` shows what was changed since.

It is here because upstream never looks at the context it is given, so a path
such as `$..*..*` could run far past the evaluation time limit on one record
(security-atlas#3263). Delete this package and go back to the module when a
release upstream checks the context.

## What was changed

- The context is checked in `visitAll` (`..`, `*` and filters), the range and
  multi-key loops, and after a walk: one that was cut short returns the
  context's error, not a shorter result.
- Imports and lint findings (spelling, one unused method).
