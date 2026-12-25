# Contributing

1. If you are not sure about something (e.g., whether a feature makes sense), open an issue first. It may save your time.
2. Fork the repository, make your changes, and open a pull request.
3. Add tests for what you change.
4. Sign off your commits with `git commit -s`. This is the [Developer Certificate of Origin](https://developercertificate.org/): you state that you have the right to contribute the code.

Security problems do not belong in the issues, see [SECURITY.md](SECURITY.md).

## Development

You need Go, Node.js 26 and [mise](https://mise.jdx.dev). `mise install` installs [Task](https://taskfile.dev) and the linters in the versions of `mise.toml`.

```sh
mise install    # install Task and the linters
task web:deps   # install the frontend dependencies
task build      # build the UI and the binary
./kapi --demo   # run it without an AI server
task test
task check      # run all linters
task hooks      # run them before every commit
```

For work on the UI, start `./kapi --demo` in one terminal and `KAPI_DEV_API=http://127.0.0.1:9090 task dev` in another. Changes then show up without a new build.

- The API is defined in `api/openapi.yaml` and `api/portal/openapi.yaml`. After a change there, run `task generate`.
- `task check` takes about three seconds and checks every type of file in the repository. `scripts/check.sh` has the list, and the CI runs the same.
- `task test:fuzz` runs the fuzz tests.
- `task screenshots` takes the pictures of the README again. It needs Chrome and ffmpeg.
- `task demo:site` builds the browser demo.

[AGENTS.md](../AGENTS.md) describes the code base and its rules, and [docs/adr/](../docs/adr/) has the reasons behind them.

Commit messages have the format `type(scope): description`, with a body that explains what changed and why.
