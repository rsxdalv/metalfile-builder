# metalfile-mcp in Go

A port of `../src/index.ts` with no dependencies outside the standard library.
The milestone is parity: for the same requests it sends the same bytes and
writes the same files as the Node server, old bugs included.

```bash
go build -o metalfile-mcp .
```

It serves MCP on stdio, and like the Node server resolves relative paths against
its working directory.

## Parity tests

`parity_test.go` runs both servers on the same requests and compares every reply
line and every file left behind. It needs `node` (22.18 or later, to run the
TypeScript directly) and the Node dependencies; without them the tests are
skipped.

```bash
(cd .. && npm ci)
go test -v ./...
PARITY_N=30000 PARITY_SEED=7 go test -run Random .
```

The tests use whatever versions `../package-lock.json` installs. The replies of
`tools/list` and the two help tools are copied from the Node server into
`static/`; change them there if the TypeScript changes.

## Layout

| Path | Stands in for |
| --- | --- |
| `main.go` | the MCP SDK's stdio server |
| `zod.go` | the zod schemas and their error reports |
| `tools.go` | the four tools |
| `fs.go` | Node's file access and its error messages |
| `internal/yaml` | `YAML.parse` and `YAML.stringify` of the `yaml` package 2.8.2 |
| `internal/jsval` | `JSON.parse`, `JSON.stringify` and JavaScript values |

`internal/yaml` is a translation of the npm package, which is under the ISC
licence: see `internal/yaml/LICENSE`.

## Known differences from the Node server

- Requests are answered one at a time, in the order received. Node handles them
  concurrently, so its replies can arrive in another order, and a `validate` sent
  right behind a `write` of the same file, without waiting, can read it too early.
- `notifications/cancelled` is ignored. Node drops the reply if the notification
  arrives in the same chunk of input as the request.
- Stack overflows are imitated with fixed limits. Node's limits (about 770 to 920
  levels of YAML nesting, about 1190 nested arrays in `write_metalfile`) depend on
  the runtime, so results can differ near them.
- YAML warnings are not printed to stderr.
- On a write to a path for which Node's recursive `mkdir` loops forever (under
  `/proc`), neither server replies, but Node also stays alive after stdin closes.
- Not reproduced: a working directory that has been deleted, JSON messages nested
  more than 100000 deep, and a fatal crash of Node from running out of memory.
