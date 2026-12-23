# Source of this package

A copy of `github.com/PaesslerAG/jsonpath` **v0.1.1** (BSD 3-clause, see
`LICENSE`): the five source files, its tests and its licence.

To see every difference from upstream, compare with the module:

```sh
go mod download -json github.com/PaesslerAG/jsonpath@v0.1.1   # prints "Dir"
diff -r --strip-trailing-cr <Dir> internal/jsonpath
```

It is here because upstream never looks at the context it is given, so a path
such as `$..*..*` could run far past the evaluation time limit on one record
(security-atlas#3263). Delete this package and go back to the module when a
release upstream checks the context.

## What was changed

- The context is checked in `visitAll` (`..`, `*` and filters), the range and
  multi-key loops, and after a walk: one that was cut short returns the
  context's error, not a shorter result.
- Imports and lint findings (spelling, one unused method, one `Fprintf`).
- What this repo's commit hooks reformat: gofmt comment layout, the CRLF line
  endings of `path.go`, and the final newline of `LICENSE`.
- `limit_test.go` is new here.
