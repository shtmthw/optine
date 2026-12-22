# Secure Mode

[← back to the main README](../../README.md)

Secure Mode lets the agent work without you trusting what it runs. Type
`/sandb` in a session to turn it on. bash then runs in a bubblewrap sandbox
over a read-only copy of your workspace, everything the agent changes is
staged outside your files, and nothing reaches them until you review it and
merge it. `internal/harnessSandbox` holds the platform check, the sandbox
profile, the staged view the tools work on, review, merge and the staging
history behind `/revert` and `/rewind`.

![Secure Mode switched on: the header says secure, nothing staged](../../screenshots/secure-mode-on.png)

Secure Mode stays on for the session: `/new` and `/resume` keep it on, and a
session saved in Secure Mode reopens in it. The header shows `secure` and how
many entries are staged.

## What changes in Secure Mode

1. **Every bash command runs in its own sandbox,** with new user, pid, ipc,
   network, uts and cgroup namespaces, no capabilities, and no way to create
   new user namespaces. When the command ends, everything it started ends
   with it.
2. **Your workspace is the read-only lower layer of an overlay.** Everything
   the agent creates, changes or deletes lands in a staging dir under
   `~/.config/optine/sandboxes/<session>/`, outside the workspace. The agent
   sees your files with its own changes on top, across any number of
   commands and messages.
3. **The file tools follow the same rules.** `read_file`, `write_file` and
   `edit_file` read the staged copy when there is one, write only into
   staging, refuse paths outside the workspace, and do not follow symlinks.
   `read_file` reads only what sandboxed bash could read. The one exception
   is the [memory notebook](../harnessMemory/README.md): `read_file` and
   `edit_file` use it in place, without a prompt, as in Casual Mode. A
   symlink or hardlink in its place is refused.
4. **Your home dir is an empty tmpfs inside the sandbox.** Toolchain bin
   dirs listed in `~/.config/optine/sandbox.json` are mounted read-only at
   their real paths. The defaults are `~/go/bin`, `~/.cargo/bin`,
   `~/.rustup`, `~/.local/bin`, `~/.nvm/versions`, `~/.bun/bin` and
   `~/.deno/bin`. Entries that overlap credential dirs (`~/.ssh`, `~/.aws`,
   `~/.config` and so on) or optine's config are refused, and Secure Mode
   does not start. Tool caches (Go, npm, pip, cargo, yarn, bun) go to a
   per-session cache dir.
5. **The sandbox has no network.** A relay inside it (the optine binary
   itself) forwards `127.0.0.1:3128` to optine's
   [proxy](../harnessProxy/README.md), and `HTTP_PROXY`, `HTTPS_PROXY` and
   `ALL_PROXY` point there. Tools that do not use HTTP proxies (plain ssh,
   raw sockets, UDP, most database drivers) fail, and that is intended.
6. **The bash classifier and its prompts work as in Casual Mode,** but they
   resolve paths through the sandbox's view, so a directory the agent
   created there exists for them too.
7. **A seccomp filter refuses system calls a build does not need.** ptrace,
   `process_vm_readv`, `process_vm_writev`, `pidfd_getfd` and io_uring are
   blocked, and sockets are limited to unix, TCP/IP and the netlink lookups
   name resolution uses. IP sockets have to stay, since tools reach the relay
   on `127.0.0.1`; the network namespace keeps them inside. Debuggers (gdb,
   strace, dlv) and 32-bit programs do not run in the sandbox.
8. **There is no fallback.** If the sandbox cannot be built, Secure Mode does
   not start and says why. bash never runs unsandboxed in a Secure session.

## Reviewing and merging

| Command | What it does |
| --- | --- |
| `/review` | Decide on each staged change: accept, reject or skip. Never writes your files |
| `/merge` | Write the accepted changes into your workspace, after you confirm. Reviews first if nothing is accepted yet |
| `/discard` | Throw away every staged change, after you confirm |
| `/revert` | Undo the latest merge; its changes go back into staging for another review |
| `/redo` | Apply the merge the last `/revert` undid again |

<table>
  <tr>
    <td width="50%"><img src="../../screenshots/secure-review-list.png" alt="The review list: two modified source files and a generated __pycache__ group"></td>
    <td width="50%"><img src="../../screenshots/secure-review-diff.png" alt="One staged change shown as a side-by-side diff against the current file"></td>
  </tr>
</table>

**`/review`** lists every staged change, then shows each one as your file as
it is right now beside the agent's version, hunk by hunk with line numbers:
removed lines in red, added lines in green (stacked on screens narrower than
100 columns). A line you changed after the agent copied the file shows as
removed, so you see exactly what a merge would overwrite.

- A rejected change is dropped from staging right away and your file is left
  as it is. The model is told which changes you rejected.
- An accepted change waits for `/merge`, however many reviews you run.
  Accepted-but-unmerged changes are shown in one "waiting for /merge" block.
- Skipping keeps an earlier decision.
- Generated and dependency dirs (`node_modules`, build output, caches,
  gitignored dirs) are one item each, and so is a deleted or replaced
  directory, or a directory in place of a file. Each still needs a decision.
- Lists of files show eight rows; click "show more" under one to see the
  rest.
- Risky changes are flagged: `.git` hooks and config, Makefiles and other
  build scripts, `package.json`, CI configs, `.envrc`, shell startup files,
  changed executable bits, and symlinks that point outside the workspace.
- You may accept all plain source files at once (not risky, not bulk), but
  only by choosing to. Nothing is ever accepted by default.

![The merge confirmation: two files accepted, __pycache__ rejected, merge now or later](../../screenshots/secure-merge.png)

**`/merge`**, and only `/merge`, writes accepted changes into your
workspace, after you confirm. A file that changed since you reviewed it is
not written; it is shown again for a fresh decision. Writes go through a
temp file and rename, keep the staged mode, and never go through a symlink.
The model is told what you merged and what you rejected; like every such
note (discards, reverts), it is saved with the session at once, so it still
reaches the model if you quit and resume first.

**`/revert`** undoes the latest merge and puts its changes back into staging
for another review, and **`/redo`** applies it again. If you edited a merged
file since, optine shows the diff and asks before replacing it, and a
directory the merge created that you have since put files in is kept.

**`/rewind`** covers Secure Mode as well, as soon as you pick the message:
merges made after it are undone, and staging goes back to how it was when
that message started. See [rewinding](../harnessSession/README.md#rewinding).

## What Secure Mode guarantees

- The agent's bash and file tools cannot change your workspace, your home
  dir, optine's config, the network allowlist or the staging dir behind your
  back.
- Nothing they stage reaches your files without your decision on it.
- Every network request from sandboxed bash goes through the proxy.
- Every network, merge, reject, discard, revert and rewind decision is in the
  [audit log](../harnessPermissions/README.md#the-audit-log).

## What it does not guarantee

1. **Reads are broad.** Sandboxed bash can read your whole workspace,
   including `.env` files and other secrets in it, and the system dirs
   mounted read-only (`/usr`, parts of `/etc`). The classifier still refuses
   commands that name a [sensitive path](../harnessPermissions/README.md#sensitive-paths),
   but a recursive `grep -r` or `diff -r`, or a program you approved, reads
   them anyway. Anything it can read, it can send to a domain you allowed.
2. **Review fatigue is real.** A merge is only as safe as your reading of it.
   The risky flags help, but they are a short list.
3. **`web_search` runs in optine itself,** not in the sandbox. It asks before
   each search unless you chose always. The memory notebook is edited in
   place without review, and it is part of every future system prompt.
4. **Editing your files while a sandboxed command runs** is undefined
   overlay behaviour (it will not crash, but the command may see a mix).
   Edit between commands.
5. **The seccomp filter is a short denylist,** not an allowlist. It closes the
   calls named above; a kernel bug reachable through any other call is still
   reachable from the sandbox.
6. **Every run snapshots the staging dir,** which reads every staged file, so
   a very large staging dir (a fresh `node_modules`) makes that slower.

## Requirements

Secure Mode is Linux only; macOS and other systems run Casual Mode. optine
checks the requirements by actually launching a test sandbox:

1. bubblewrap 0.10 or newer (`/usr/bin/bwrap` is preferred, then your
   `PATH`).
2. Unprivileged user namespaces. Ubuntu 24.04 and later block them through
   AppArmor (`kernel.apparmor_restrict_unprivileged_userns=1`) until bwrap
   has an AppArmor profile that allows them.
3. overlayfs inside a user namespace (Linux 5.11 or newer), on a config dir
   filesystem with `user.*` xattrs (ext4, btrfs, xfs, or tmpfs on 6.6+).
4. An amd64 or arm64 machine, which the seccomp filter is written for.

## Testing

The tests run real sandboxes and skip where bubblewrap cannot run, including
escape tests, a test that makes every filtered system call from inside, and
`TestRandomFlows`, which checks random sequences of merges,
reverts, redos, rewinds and discards against a model of the expected state.
See [development](../README.md#development).
