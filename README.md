<p align="center"><img src="internal/admin/static/logo.png" width="112" alt="kapi logo"></p>

# kapi

[![build](https://img.shields.io/github/actions/workflow/status/utkuozdemir/kapi/build.yml?branch=main&label=build&style=flat-square)](https://github.com/utkuozdemir/kapi/actions/workflows/build.yml)
[![latest release](https://img.shields.io/github/v/release/utkuozdemir/kapi?style=flat-square)](https://github.com/utkuozdemir/kapi/releases)
[![Artifact Hub](https://img.shields.io/endpoint?url=https://artifacthub.io/badge/repository/kapi&style=flat-square)](https://artifacthub.io/packages/helm/kapi/kapi)
[![license](https://img.shields.io/github/license/utkuozdemir/kapi?style=flat-square)](LICENSE)

Multi-user gateway for local LLMs, with a queue, access levels and budgets.

`kapi` (*kapı*, Turkish for door) is made for homelabs and other self-hosted setups, where one machine runs the models and several people use it. It sits in front of oMLX, Ollama, LM Studio, llama.cpp, vLLM, SGLang or any other server with an OpenAI-compatible API. Everyone gets their own key, requests wait for their turn when the memory is full, and you see who uses what.

**[Try the demo in your browser](https://utkuozdemir.github.io/kapi/)**. It runs `kapi` itself inside the page, with simulated users.

![A request waits for memory, and starts when its model fits](docs/screenshots/demo.gif)

*Two large models do not fit into memory together. The second request waits instead of failing, and starts when the first model can be unloaded (played at double speed).*

---

> [!WARNING]
> Heads up: this is a side project I maintain in my spare time. I might take a long time to look at issues or PRs, or not get to them at all. Sorry in advance, and thanks for understanding.

---

## Features

- **Requests wait instead of failing.** When a model does not fit into memory next to the ones in use, its request waits in a queue. Users take turns, so nobody can block the models for the others.
- **You decide who goes first.** Give someone a higher access level for a few hours, pause a user, or keep the models for yourself.
- **Budgets.** For example, 30 minutes of computing time per 5 hours and 3 hours per week.
- **A page for your users.** They see their own requests, limits and models, and get ready-made configs for tools such as OpenCode, Claude Code and Codex.
- **Usage statistics.** Tokens, speed, cache hits and active time by user, model and tool. The data stays on your machine, and prompts and answers are never stored.
- **Several upstreams.** An upstream is an AI server or a provider such as OpenRouter, OpenAI, Anthropic or Google. All models appear in one list, with names such as `mac/qwen3-30b`, and you choose who may use them. Upstreams on the same machine can share one queue and one memory limit.
- **Automation.** Everything in the UI is also available through an API and MCP. A command line tool covers the daily work. Prometheus metrics and Grafana dashboards are included.

It is a single binary with no other services to run.

## Quick start

Look around first, without an AI server:

```sh
docker run --rm -p 8080:8080 -p 127.0.0.1:9090:9090 ghcr.io/utkuozdemir/kapi:latest --demo --admin-listen :9090
```

Open <http://localhost:9090>.

For your own AI server, [install](docs/INSTALL.md) `kapi` and start it:

```sh
kapi
```

Open <http://localhost:9090>. The page guides you through the first steps: add your AI server as an upstream, and add a user. `kapi` creates an API key for them.

Now use `http://<your-machine>:8080/v1` as the base URL in any OpenAI-compatible tool, with this key.

You can also write a config file, for example to keep the setup in git. See [CONFIGURE.md](docs/CONFIGURE.md).

## Screenshots

![Overview with the announcements, the models in memory and the live requests](docs/screenshots/overview.png)

| Usage | Users |
|---|---|
| ![Usage by user over a week](docs/screenshots/usage.png) | ![Users with their access levels and limits](docs/screenshots/users.png) |

| Models | The page of a user |
|---|---|
| ![Models with their size, scores and access](docs/screenshots/models.png) | ![What Bob sees: the announcements, and below them the access and the upstreams](docs/screenshots/portal.png) |

## Installation

[INSTALL.md](docs/INSTALL.md) covers every platform:

- **macOS**: Homebrew or a binary, and how to start `kapi` at boot
- **Linux**: `deb` and `rpm` packages with a systemd unit, or a binary
- **Docker**: the image `ghcr.io/utkuozdemir/kapi`
- **Kubernetes**: a Helm chart
- **Windows**: a binary

## Documentation

Setting up:

- [INSTALL.md](docs/INSTALL.md): installation on every platform.
- [CONFIGURE.md](docs/CONFIGURE.md): all settings. [examples/](examples/) has complete configs.
- [PORTAL.md](docs/PORTAL.md): sign-in through Tailscale or another proxy, and the page for your users.
- [SECURITY_MODEL.md](docs/SECURITY_MODEL.md): what to expose, and what to keep private.

Using it:

- [SHARING.md](docs/SHARING.md): the queue, turns, access levels, budgets and pauses.
- [CLIENTS.md](docs/CLIENTS.md): connecting tools, supported endpoints and errors.
- [API.md](docs/API.md): the control API, `kapi ctl` and MCP.
- [METRICS.md](docs/METRICS.md): Prometheus metrics and Grafana dashboards.
- [DEMO.md](docs/DEMO.md): what the demo simulates.

How it works:

- [ARCHITECTURE.md](docs/ARCHITECTURE.md), the [decision records](docs/adr/) and the [glossary](GLOSSARY.md).

## Contributing

See [CONTRIBUTING.md](.github/CONTRIBUTING.md). Planned work is in the [issues](https://github.com/utkuozdemir/kapi/issues).

## License

[MIT](LICENSE)
