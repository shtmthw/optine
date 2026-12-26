# Network proxy

[← back to the main README](../../README.md)

In both modes, bash's network traffic goes through one proxy built into
optine. It handles HTTP (absolute URLs) and HTTPS (`CONNECT`), and decides
each request by host and port. `internal/harnessProxy` holds the proxy, the
per-workspace allow and deny lists, and the relay that runs inside the
Secure Mode sandbox on Linux.

## How a request is decided

1. **On the workspace's denylist:** refused, even if it is also allowed.
2. **On the workspace's allowlist, or allowed earlier this session:**
   allowed.
3. **Anything else:** you are asked while the command runs. With no command
   running to ask for, it is denied.

Names are resolved only after a request is allowed, so the sandbox needs no
DNS that data could leak through (on Windows it can still
[look names up](../harnessSandbox/README.md#what-it-does-not-guarantee)). A name that resolves to this machine is refused;
approve `127.0.0.1:port` itself to reach a local server.

## The prompt

| Mode | Answers |
| --- | --- |
| Casual | `[y] once` · `[a] always`, meaning this host and port until optine exits · `[N] no` |
| Secure | `[y] once` · `[s] session`, until optine exits · `[a] always`, saved for this workspace · `[N] no` |

A no also holds until optine exits, so one install cannot flood you with
prompts.

## The allow and deny lists

The lists live in `~/.config/optine/network/<id>.json`, one file per
workspace, outside the workspace. The agent can never write them: they are
not mounted into the sandbox, and the permission policies refuse agent
writes to them in both modes.

```json
{ "workspace": "/home/you/project", "allow": ["pypi.org:443"], "deny": ["tracker.example.com"] }
```

"Always" saves an exact `host:port`. You can add entries by hand: a host
without a port matches any port, and a wildcard such as `*.example.com` (or
`*.example.com:443`) matches subdomains only. Deny entries beat allow
entries.

## Casual Mode and Secure Mode

**In Casual Mode** there is no sandbox, so the proxy is cooperative: bash is
pointed at it through the proxy environment variables, and a tool that
ignores them goes straight out. `/network` lets you allow every domain until
optine exits, for installs that reach many hosts; the denylist still applies,
and the choice is recorded in the audit log.

**In Secure Mode** the proxy is all the network there is, and `HTTP_PROXY`,
`HTTPS_PROXY` and `ALL_PROXY` point to it. On Linux the sandbox has no network
of its own: a relay inside it (the optine binary started as the relay) listens
on `127.0.0.1:3128` and forwards to the proxy. On macOS and Windows the proxy
listens on a loopback port that only the sandbox has the password for, and the
system blocks every other connection. The proxy is the only way out, so tools that do not speak HTTP proxies
(plain ssh, raw sockets, UDP, most database drivers) cannot connect. Secure
Mode ignores `/network` and always asks.

Every network decision is recorded in the
[audit log](../harnessPermissions/README.md#the-audit-log).
