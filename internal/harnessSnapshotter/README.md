# Snapshots and reverting

[← back to the main README](../../README.md)

optine snapshots your working directory before and after every agent run.
`internal/harnessSnapshotter` takes those snapshots and restores them for
`/revert`, `/redo` and [`/rewind`](../harnessSession/README.md#rewinding).

## Two backends

| Backend | Used when | Stored in |
| --- | --- | --- |
| git-backed | git is installed when the session is created | `~/.config/optine/gitBasedSnapshots/` |
| content-addressed | git is not available | `~/.config/optine/nonGitBasedSnapshots/` |

Neither touches your own repository. The backend is chosen once, when a
session is created, and saved with it. Resuming never detects git again, so
a session created with git snapshots keeps them and one created with
content-addressed snapshots keeps those, even if git is installed or removed
later.

In [Secure Mode](../harnessSandbox/README.md) the agent never writes your
workspace, so the workspace is not snapshotted per run. The staging dir is,
for `/rewind`, and merges have their own history for Secure Mode's `/revert`
and `/redo`.

## `/revert` and `/redo`

`/revert` uses the latest complete before-and-after pair: it puts changed or
deleted files back and removes files that run created. `/redo` undoes a
`/revert`, putting the latest run's changes back.

- Snapshots belong to the session, so this works after `/resume` as long as
  you are in the same directory.
- `/revert` only touches files. It does not remove messages from the
  conversation; use `/rewind` for that.
- If the latest run has only a before snapshot, or none at all, `/revert`
  leaves the working directory alone and says there is no complete pair to
  restore.
