# Source of this package

A copy of `github.com/PaesslerAG/jsonpath` **v0.1.1** (BSD 3-clause, see
`LICENSE`): the five source files, its tests and its licence.

|                 |                                                           |
| --------------- | --------------------------------------------------------- |
| Version         | v0.1.1                                                    |
| Commit          | `c18d0f043db32b5d4295e14c6518fa9160e45d15` (tag `v0.1.1`) |
| Module checksum | `h1:c1/AToHQMVsduPAa4Vh6xp2U0evy4t8SWp8imEsylIk=`         |
| Licence         | BSD 3-clause, Copyright (c) 2017 Paessler AG              |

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
  multi-key loops, and after a walk (a path's and a placeholder object's): one that was cut short returns the
  context's error, not a shorter result.
- Imports and lint findings (spelling, one unused method, one `Fprintf`).
- What this repo's commit hooks reformat: gofmt comment layout, the CRLF line
  endings of `path.go`, and the final newline of `LICENSE`.
- `limit_test.go` is new here.

## Taking a later upstream release

Nothing updates this package on its own: it is no longer in `go.mod`, so
dependency bots and vulnerability scanners do not see it. To take a release:

1. If it checks the context, delete this package and require the module again.
2. Otherwise diff the two releases (`go mod download -json` for each, then
   `diff -r`), apply that diff here, keep the changes listed above, and update
   the table.
3. Run `go test ./internal/jsonpath/ ./internal/eval/`. `limit_test.go` fails
   if a time-limit check was lost.
