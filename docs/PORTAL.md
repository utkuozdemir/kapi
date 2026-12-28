# Portal and sign-in

The portal is the page for your users. There, they see:

- the announcements of the admins
- their access, their running and waiting requests, and their budgets
- the memory of the upstreams which report it, and which of their models are loaded
- their own activity and usage, and the total usage of everyone without names
- configs for OpenCode, Claude Code, Codex and other tools, ready to copy

They can cancel their own requests. They can also create API keys, if you turn that on.

`kapi` has no login page. Instead, a proxy in front of it signs the users in and passes on who they are in an HTTP header. Tailscale Serve, Authelia, Authentik, oauth2-proxy and Cloudflare Access can do this.

## Setup

The portal has its own address, the trusted-header listener:

```yaml
trusted_proxy_listen: "127.0.0.1:8081"
trusted_header: Tailscale-User-Login

users:
  bob:
    name: Bob
    role: member
    identity: bob@example.com # the value of the header
```

With Tailscale Serve on the same machine:

```sh
tailscale serve --bg --https=443 http://127.0.0.1:8081
```

[examples/trusted-header.yaml](../examples/trusted-header.yaml) is a complete config.

> [!IMPORTANT]
> `kapi` believes the header. Anyone who can open this port directly can claim to be anyone. Listen on `127.0.0.1`, or allow only the proxy with a `NetworkPolicy`.

On this address, tools do not need an API key either, because the proxy already identified the user. In the statistics, these requests appear under the client `<user>_trusted`, such as `bob_trusted`.

## Adding users automatically

By default, an unknown user gets a `401`. `trusted_auto_provision` changes this:

- `allow` creates a user with the role `member` at the first visit.
- `paused` does the same, but an admin must resume the user before they can send requests.

The users are saved in the state file, so `state_file` must not be empty. Up to 64 users can be created this way. An admin can rename or delete them. A deleted user can come back if the proxy still lets them in.

Set `trusted_name_header` to the header with the display name, for example `Tailscale-User-Name`.

## Announcements

Use an announcement to tell your users about changes, such as a new model or an update of the machine. Click **New announcement** on the **Overview** page of the admin UI. It then appears at the top of the first page of the portal, for everyone.

An announcement has a title and a text. The text can contain Markdown: headings, bold, italic, code, links and lists. HTML does not work. A link such as `[Connect](/connect)` opens a page of the portal.

Without an end, an announcement stays until you remove it. The page shows the newest three, and the older ones after a click. Users can collapse an announcement, and their browser remembers it, but they cannot remove it.

Everyone sees the whole text, also the names of models which they cannot use.

## API keys created by users

With `policy.max_user_api_keys` above `0`, each user can create that many keys in the portal. The keys work only on `proxy_listen`, for tools which cannot go through the proxy. `kapi` stores only a hash of each key.

If you remove somebody from your proxy, also revoke their keys, or remove the user from `kapi`. Otherwise, their keys still work.

## Looking at the portal as an admin

Choose a user under **View as...** in the admin UI. You see the same pages with the same data as this user, and the buttons which change something are disabled.
