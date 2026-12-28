# Demo

The demo shows `kapi` with a month of history and live requests, without an AI server.

- **In the browser:** <https://utkuozdemir.github.io/kapi/>
- **On your machine:** `kapi --demo`, then open <http://localhost:9090>

You can change everything except the upstream OpenRouter, which behaves as if it came from a config file. The demo keeps its data in memory. To get the initial state back, reload the page of the browser demo, or restart `kapi --demo`.

## What it simulates

The demo has four upstreams in three pools:

| Pool | Upstreams |
|---|---|
| Mac Studio | An oMLX server with 104 GiB of memory and 11 models, and a server which creates images. They share one queue. |
| DGX Spark | An Ollama server with 119 GiB of memory and two models, which do not fit into it together. |
| OpenRouter | A provider with two models. Members can use only the one which Alice has allowed. |

The models and their scores are real, and the sizes and speeds are close to the real ones. The answers, the users and the history are made up. The demo never contacts OpenRouter.

| User | What happens |
|---|---|
| Alice | Admin. Has written four announcements. A coding agent works with a large model, and she uses a model of OpenRouter which members cannot see. |
| Bob | Chats with another large model. The two models do not fit into memory together, so Alice or Bob often waits. |
| Carol | Used up her 5-hour budget, so her requests are refused. |
| David | Has high access to the Mac Studio for 2 hours. |
| Elena | Talks to a voice assistant, which uses three small models. Has top access to the DGX Spark for an hour. |
| Frank | Processes documents with low access to the Mac Studio, and has an automation on the DGX Spark. |
| Grace | On vacation and paused. |

Everything except the AI servers is the real `kapi`. The live requests go through the same proxy, queue and limits as in a normal setup.

With the local demo, you can also send requests. The key of a client is `kapi_demo_` followed by its ID:

```sh
curl http://localhost:8080/v1/chat/completions \
  -H 'Authorization: Bearer kapi_demo_bob_open_webui' \
  -H 'Content-Type: application/json' \
  -d '{"model": "Inkling-2-Mini-oQ4e-mtp", "messages": [{"role": "user", "content": "Hi"}]}'
```

The simulated servers always answer in the format of `/v1/chat/completions`, so tools which use `/v1/messages` or `/v1/responses` do not work with it.

## How the browser demo works

`kapi` is compiled to WebAssembly and runs inside the page. No server is involved, and the demo sends nothing over the network. The page downloads about 11 MB at the start.

`task demo:site` builds it into `web/dist-demo`. [ADR 0017](adr/0017-browser-demo-as-webassembly.md) has the details.
