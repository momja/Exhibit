# Local evaluation adapter

[exhibit-eval](https://github.com/momja/exhibit-eval) owns the suites, scoring,
reports and prompt evolution. Build this adapter from the Exhibit revision
you want to evaluate. It runs separately from the production server.

```sh
make assets
go build -o bin/exhibit-eval-adapter ./cmd/exhibit-eval-adapter
export EXHIBIT_EVAL_ADAPTER="$PWD/bin/exhibit-eval-adapter"
```

The client reads `describe` for the protocol version, build revision when
available, default role and provider variable names. For each variant it
starts `serve`, sends configuration over stdin, and reads a loopback URL,
temporary bearer token and rendered system prompt from stdout. It then uses
the existing HTTP and event stream routes. Closing stdin stops the instance.

Run only with trusted clients and tool extensions. Each instance requires a
fresh directory for its database, blobs and agent files. The client normally
removes this directory. Treat retained files, model output and logs as private.
See the [protocol](https://github.com/momja/exhibit-eval/blob/main/docs/adapter.md).
