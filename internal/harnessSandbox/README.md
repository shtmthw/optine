# Secure Mode

[← back to the main README](../../README.md)

Secure Mode lets the agent work without you trusting what it runs. Type
`/sandb` in a session to turn it on. bash then runs in a sandbox that cannot
write your workspace, everything the agent changes is staged outside your
files, and nothing reaches them until you review it and merge it. It works on
Linux, macOS and Windows, with the sandbox each system has.
`internal/harnessSandbox` holds the platform checks, the sandboxes, the staged
view the tools work on, review, merge and the staging history behind `/revert`
and `/rewind`.

![Secure Mode switched on: the header says secure, nothing staged](../../screenshots/secure-mode-on.png)

Secure Mode stays on for the session: `/new` and `/resume` keep it on, and a
session saved in Secure Mode reopens in it. The header shows `secure` and how
many entries are staged.

## What changes in Secure Mode

1. **Every bash command runs in its own sandbox.** When the command ends,
   everything it started ends with it. What the sandbox is made of depends on
   the system, see [below](#the-sandbox-on-each-system).
2. **Your workspace is read-only.** Everything the agent creates, changes or
   deletes lands in a staging dir under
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
4. **Your home dir is out of reach.** Commands get an empty one. Toolchain
   dirs listed under `readOnly` in `~/.config/optine/sandbox.json` can be read
   at their real paths. The defaults are `~/go/bin`, `~/.cargo/bin`,
   `~/.rustup`, `~/.local/bin`, `~/.nvm/versions`, `~/.bun/bin` and
   `~/.deno/bin`, and on Windows the folders of per-user Python, nvm and
   Scoop. Entries that overlap credential dirs (`~/.ssh`, `~/.aws`,
   `~/.config`, `~/Library/Keychains` and so on) or optine's config are
   refused, and Secure Mode does not start. Tool caches (Go, npm, pip, cargo,
   yarn, bun) go to a per-session cache dir.
5. **The only network is optine's [proxy](../harnessProxy/README.md),** where
   `HTTP_PROXY`, `HTTPS_PROXY` and `ALL_PROXY` point. Tools that do not use
   HTTP proxies (plain ssh, raw sockets, UDP, most database drivers) fail, and
   that is intended.
6. **The bash classifier and its prompts work as in Casual Mode,** but they
   resolve paths through the sandbox's view, so a directory the agent
   created there exists for them too.
7. **There is no fallback.** If the sandbox cannot be built, Secure Mode does
   not start and says why. bash never runs unsandboxed in a Secure session.

## The sandbox on each system

| | Linux | macOS | Windows |
| --- | --- | --- | --- |
| **Built from** | bubblewrap: namespaces, overlayfs, seccomp | Seatbelt, the kernel's own sandbox, through `sandbox-exec` | A local account made for it, a restricted token of low integrity, a job object |
| **Workspace** | Read-only layer of an overlay, at its own path | A private copy, a clone on APFS | A private copy |
| **Home** | An empty tmpfs | Refused by the profile | Refused by Windows: another user's files |
| **Network** | None. A relay inside forwards `127.0.0.1:3128` to the proxy | The profile allows only the proxy's port | The Windows Filtering Platform allows the account only ports 41840 to 41871 on `127.0.0.1`, which the proxy uses |
| **Processes** | A pid namespace | Same-sandbox signals only; everything in the sandbox is killed at the end | A job object ends them; your own processes cannot be opened |
| **To install** | bubblewrap | Nothing | A one-time setup as administrator |

**On Linux** the sandbox has new user, pid, ipc, network, uts and cgroup
namespaces, no capabilities, and no way to create new user namespaces. A
seccomp filter refuses system calls a build does not need: ptrace,
`process_vm_readv`, `process_vm_writev`, `pidfd_getfd` and io_uring are
blocked, and sockets are limited to unix, TCP/IP and the netlink lookups name
resolution uses. IP sockets have to stay, since tools reach the relay on
`127.0.0.1`; the network namespace keeps them inside. Debuggers (gdb, strace,
dlv) and 32-bit programs do not run in the sandbox.

**On macOS and Windows** no overlay can be mounted, so commands work in a copy
of the workspace:

- Before a command, optine brings the copy up to date with your files and what
  is staged. After it, the differences are staged. Only what changed since the
  last command is copied.
- The copy is somewhere else, but the model does not notice: your workspace's
  path is translated in commands, in their output, in links and in the text
  files they write.
- Connections to `localhost` are closed, also between a server and a client
  that the same command starts. Tests that need them work with
  `"localhost": true` in `sandbox.json`, which gives commands every port on
  your machine, including your own databases and dev servers.
- The proxy listens on a loopback port and takes a password that only the
  sandbox gets, so no other program can use what you allowed.

**The Windows setup.** Windows cannot fence in a program that runs as you, so
Secure Mode has an account of its own. The first `/sandb` offers to make it,
and Windows asks for administrator rights that one time.
`optine sandbox-setup` does the same from a terminal. It adds:

- a local account `optine-…` without rights, with a random password that only
  you can decrypt,
- firewall rules that block everything for that account but the proxy,
- a folder in `C:\ProgramData\optine` for the copies.

`optine sandbox-remove` takes all of it away again, with the read access the
account got to the `readOnly` folders.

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

On macOS:

1. **Names and sizes of files outside your home dir can be seen,** though not
   their contents.
2. **Some tools need help.** The certificate service is out of reach, so recent
   versions of pip need `--use-deprecated=legacy-certs`, and programs built
   with Go older than 1.27 cannot verify HTTPS. Setuid programs such as `ps`
   do not run.

On Windows:

1. **Name lookups are not stopped.** Windows resolves names in a service of its
   own, which the firewall rules for the account do not cover. A command
   cannot connect to anything but the proxy, but it can put a little data into
   the names it looks up.
2. **What every user of the computer may read, the sandbox can read:** often
   also folders on other drives, or directly on `C:\`. Your profile is not
   among them.
3. **Windows' own TLS does not work in the sandbox.** git, Go, Node, Python and
   other programs with their own TLS do HTTPS; curl, PowerShell and .NET do not.
   Programs of another MSYS2 or Cygwin installation do not start.
4. **Two optine sessions share the account,** so their commands take turns.

## Requirements

optine checks the requirements by actually launching a test sandbox, which has
to stage a write and must reach neither your files nor the network.

**macOS** needs nothing more. A workspace on APFS, like every Mac's own disk,
is copied in moments and takes no extra space.

**Windows** needs the setup above, 64-bit Windows, Git for Windows, and the
workspace and optine's config dir on NTFS or ReFS disks. The copy takes as much
space as the workspace.

**Linux** needs:

1. bubblewrap 0.10 or newer (`/usr/bin/bwrap` is preferred, then your
   `PATH`).
2. Unprivileged user namespaces. Ubuntu 24.04 and later block them through
   AppArmor (`kernel.apparmor_restrict_unprivileged_userns=1`) until bwrap
   has an AppArmor profile that allows them.
3. overlayfs inside a user namespace (Linux 5.11 or newer), on a config dir
   filesystem with `user.*` xattrs (ext4, btrfs, xfs, or tmpfs on 6.6+).
4. An amd64 or arm64 machine, which the seccomp filter is written for.

## Testing

The tests run real sandboxes on all three systems, including escape tests, a
test that makes every filtered system call from inside on Linux, and
`TestRandomFlows`, which checks random sequences of merges, reverts, redos,
rewinds and discards against a model of the expected state. They skip where the
sandbox cannot run, unless `OPTINE_REQUIRE_SECURE=1` is set, as in CI. On
Windows they need the setup: `go run ./cmd/agent sandbox-setup`.
See [development](../README.md#development).
