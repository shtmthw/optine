# Approvals and the safety model

[← back to the main README](../../README.md)

`internal/harnessPermissions` decides what the model may do without asking.
It parses every bash command, applies the path policies of the file tools,
asks you when a person has to decide, and writes the audit log. This is the
safety model of Casual Mode, the default. [Secure Mode](../harnessSandbox/README.md)
adds an OS-level sandbox on top of it.

![An approval prompt for python3 -m unittest, with the classifier's reason and the once, always and no buttons](../../screenshots/session-fix-and-test.png)

## The bash classifier

The workspace root is set once at startup from your working directory; the
model never chooses it. Every bash command is parsed (with `mvdan.cc/sh`)
into a list of actions. Each action has the paths it touches, resolved with
symlinks followed and `cd` tracked through the command line, and a set of
classes:

| Class | Examples | Without a prompt? |
| --- | --- | --- |
| read | `ls`, `cat`, `grep`, `find`, `diff` | yes, inside the workspace and approved directories |
| write | `mkdir`, `touch`, `cp`, redirects like `> file` | yes, inside the workspace and approved directories |
| delete | `rm`, `rmdir`, `mv` | never: always asks |
| network | `curl`, `wget` | never: always asks, and the [proxy](../harnessProxy/README.md) decides per host |
| exec | any other program, such as `python3`, `go test` or `npm` | never: always asks, because what a program does cannot be known in advance |

A command the parser cannot fully analyze is denied: command substitution,
backticks, variables, loops, subshells, heredocs, background jobs and brace
expansion. Sensitive paths are refused outright (see below).

The approval prompt shows the exact command and arguments, the model's
description, and the classifier's reason, for example *"asked because it runs
a program whose effects can't be checked … `python3 -m unittest [exec]`"* or
*"asked because it touches /, outside approved directories"*.

### On macOS and Windows

The rules are the same on every system. What a path means is not, so it is
worked out the way the system does it:

- **Case.** Both open `.env` when asked for `.ENV`, so sensitive names and
  optine's own files are recognized in any case.
- **macOS's `find`** takes paths where GNU find does not (`-x /etc`,
  `-f /etc`). They are checked too.
- **Windows paths in Git Bash.** `C:/dir`, `'C:\dir'`, `/c/dir` and `/tmp` are
  mapped to the folder they open before they are checked, and so is a `..`
  that climbs out of the drive. An unquoted `C:\dir` is refused with a hint,
  because bash drops the backslashes.
- **Windows links and names.** Directory junctions count as links, and short
  names (`PROGRA~1`) are resolved. Network paths (`\\server\share`) outside
  the workspace's own share are refused without looking at them, because
  looking already sends your credentials to the server. Device names (`nul`)
  and alternate data streams are not accepted as files.

## Answering a prompt

| Answer | Effect |
| --- | --- |
| `y` (once) | Allow this one call |
| `a` (always) | bash: allow this exact command in this exact directory for the session, never the whole tool. File tools: approve that directory for `read_file`, `edit_file` and `write_file`, and for safe bash reads and writes, for the rest of the process |
| anything else | Deny; the model is told the call was rejected |

You can type the key and press enter, or click a button. The workspace and
every directory in it when optine starts are approved from the beginning.

Network prompts from the proxy work the same way in Casual Mode, where `a`
allows that host and port until optine exits. Secure Mode's network prompt
has four answers; see [the network proxy](../harnessProxy/README.md).

## Sensitive paths

Paths under `.ssh`, `.gnupg` or `.password-store`, and any `.env*` file,
are sensitive. So is a file named like a flag that names one, such as
`--from-file=.env`, because a glob like `diff *` would expand it into that
flag.

- `read_file`, `edit_file` and `write_file` always ask for them, even inside
  an approved directory.
- bash refuses them outright, however the command names them:
  - **as a path or redirect:** `cat .env`, `echo x > .env`
  - **through a glob:** `cat .e*`, `cat */.env`. To keep this check simple,
    bash refuses any glob segment that starts with a dot, such as `ls .*`,
    and `shopt`, which could make `*` match dotfiles.
  - **as a flag's value:** `diff --from-file=.env`, `grep -f.env`,
    `find -files0-from .env`. `--exclude=` and `--exclude-dir=` may name
    one, since they only narrow what is read.

This is a small static list, checked against the paths a command names. It
does not see:

- **Files a recursive read walks into.** `grep -r KEY .` and `diff -r a b`
  are checked by the directory they start from, so they read and print any
  `.env` inside it without a prompt. Telling secrets apart from other data
  in their output is not reliable, so this is left as is. Keep secrets out
  of the workspace if the model must not see them.
- **A program that opens the path itself,** which is why exec always asks.
  Secure Mode does not hide these files either; see
  [what it does not guarantee](../harnessSandbox/README.md#what-it-does-not-guarantee).

## File writes

`write_file` only creates new files, and `edit_file` only changes existing
ones. `write_file` rejects a symlink as the target or anywhere in the parent
chain, so the model cannot write through a link you never checked. Reading optine's own saved tool output
never asks, since the model has already seen it; writing or deleting there
still asks.

## The audit log

Every bash decision is appended to `~/.config/optine/audit.jsonl` before the
command runs. If the record cannot be written, the command does not run.
Once the command finishes, its exit code is recorded too. `edit_file` and
`write_file` record each denial and, after the change, each edit or new file.
`read_file` and `web_search` are not recorded. In Secure Mode every network,
merge, reject, discard, revert and rewind decision is recorded as well.

These are the records of the approval in the screenshot above, then its
exit code, then a Secure Mode merge from the same demo:

```json
{"time":"2026-12-06T13:20:32.390007567Z","command":"python3 -m unittest","dir":"/home/matthew/projects/ledger","actions":[{"Argv":["python3","-m","unittest"],"Dir":"/home/matthew/projects/ledger","Class":16,"Paths":null}],"decision":"allow","by":"user","reason":"runs a program whose effects can't be checked"}
{"time":"2026-12-06T13:20:32.432755859Z","command":"python3 -m unittest","dir":"/home/matthew/projects/ledger","decision":"exit_after_execution","exit_code":0}
{"time":"2026-12-06T13:26:12.881561999Z","command":"secure accept ledger.py","dir":"/home/matthew/projects/ledger","decision":"accept","by":"user","reason":"merged into the workspace"}
```

## Grants at a glance

- bash grants are exact (one command line in one directory) and last for the
  session.
- Directory approvals from the file tools are shared by all three file tools
  and safe bash reads and writes, and last until optine exits.
- Nothing is approved by default outside the workspace.

## Known limits

In Casual Mode, bash safety rests on the classifier and your answers. Once
you allow a program to run, it can do anything your user can do. Use
[Secure Mode](../harnessSandbox/README.md) (Linux) to run untrusted work
inside a sandbox.
