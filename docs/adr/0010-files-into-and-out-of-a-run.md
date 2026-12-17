# ADR-0010: Files into and out of a run

- **Status:** Accepted (week 4d, Part B)
- **Date:** 2026-12-14
- **Amends:** [ADR-0009](0009-agent-integration.md) decision 2 and its rejected alternative "exposing ... file upload" (the tool now takes files and names outputs), and decision 4 (the MCP line limit is no longer 1 MiB); the [threat model](../threat-model.md)'s T6 and T14
- **Keeps:** [ADR-0003](0003-snapshot-constraints.md) decision 4: the scratch disk template stays blank, and the files are written after the disk is mounted, never baked into the template or the snapshot

## Context

With Python in the guest ([ADR-0004 amendment](0004-alpine-guest-rootfs.md#amendment-2026-12-13-python-3-and-bash-through-a-lockfile)) an agent can do real work, but only on data it can type into a heredoc, and it gets back only what fits in 16 KiB of stdout. Analysing a CSV, or running a suspicious script and keeping what it wrote, needs files in and out. A run must stay what it is: a fresh VM, nothing kept.

The constraints are the message sizes already in the code: the daemon and the agent accept requests of at most 1 MiB, and the host accepts at most 64 KiB per message from the agent.

## Decision

1. **Two agent calls, both additive.** `PutFiles` is unary: the whole input fits one message. The agent writes only under `/work`, only regular files, each created new (`O_EXCL`) through `openat2` with `RESOLVE_BENEATH | RESOLVE_NO_SYMLINKS`, folders 0755, files 0644 or 0755 (`executable`); it accepts the call once, only after `MountScratch` and only before the first `Exec` after it (commands run before the mount, in the VM a snapshot is made from, do not count). `GetFiles` is server-streamed: per requested path one header (the path, a status, the size the agent saw) and then at most 32 KiB per data message. It opens with `O_NONBLOCK` (a FIFO never blocks it), `RESOLVE_NO_XDEV` (nothing mounted inside `/work`), never through a link, and checks the type before reading: a folder, a link or a FIFO is NOT_REGULAR; any other special file (a device node, a UNIX socket) cannot be opened (`/work` is `nodev`) and is ERROR with the open error.
2. **One input budget, the same numbers at every layer.** At most 16 files, 128 KiB each, 512 KiB in all; stdin and the files together at most 960 KiB, leaving the rest of the 1 MiB message for argv, env, names and framing. Nothing caps argv and env on their own: with the longest names and 16 output paths about 57 KiB (58,900 bytes) remain, and a request past 1 MiB is refused by gRPC (ResourceExhausted) before the daemon reads it, which is harmless. `TestRunInputBudget` builds the largest valid files and stdin, with the longest names, a small argv and one environment variable, and checks the message fits. `sandboxctl`, the MCP tool, the daemon, `agentclient` and the agent all call the same functions (`agent.CheckInputFiles`, `agent.CheckPaths`, `agent.OutputLimits`). Output caps are request fields, 0 meaning the default and never "no limit": at most 1 MiB per file and 4 MiB in all, at most 16 paths.
3. **Names (v1):** relative to `/work`, `/`-separated, each component `[A-Za-z0-9._-]`, at most 64 bytes, not `.` or `..`; at most 200 bytes and 6 levels; no duplicates and no path that is a folder of another. Anything else is refused with InvalidArgument naming the file (quoting it only when it is made of safe characters), never repaired.
4. **States.** Two new `RunState` values, numbers 8 and 9 (additive; the meaning of the others is unchanged): `PUTTING_FILES` between MOUNTING and RUNNING, `GETTING_FILES` between RUNNING and STOPPING. A run without files goes through neither. `PutFiles` runs (with no files) also for a run that only collects outputs: an old agent answers Unimplemented there, before the command, and the run fails with "this snapshot's agent is too old for files; run make snapshots". `ManifestFormat` goes from 4 to 5, so an old store is refused before that can happen.
5. **Result semantics.** A failed `PutFiles` fails the run (FAILED) and the command does not run. Outputs are read only when the outcome is EXITED; otherwise each path is NOT_COLLECTED with the reason. A failed `GetFiles` keeps EXITED and the exit code, and is reported per path. Each path gets one status from a fixed host vocabulary: RETURNED, TRUNCATED, MISSING, NOT_REGULAR, NOT_COLLECTED, ERROR. All but NOT_COLLECTED rest on what the guest's agent reported and are labelled **guest-reported** wherever they are shown; an agent's error text is kept apart (`agent_error`), cleaned, and in the MCP result put between the random-tag markers like program output. The host's own `detail` never quotes the guest.
6. **The host trusts nothing it receives.** `agentclient` accepts a header only for the next requested path, data only after a header that said OK, never more bytes than the smaller of its own caps and the header's size, and the stream must answer every path; any breach stops the call and makes the unanswered paths ERROR. A file's bytes are passed on only once the file is complete. SHA-256 is computed by the host from the bytes it received (and, for inputs, sent).
7. **Returned bytes live only in the Run stream**, as `FileChunk` events after the last output and before the result. They never go into `Logs` or the daemon's run registry, which keeps names, sizes, hashes and statuses only. The audit record gets `files_in` (path, size, SHA-256, executable) and `files_out` (requested path, status, size, SHA-256, host detail), both `omitempty`, so older records still verify; contents are never recorded.
8. **The MCP tool** takes `files` (`{path, content, executable?}`, UTF-8 text) and `outputs` (at most 8 paths); the schema keeps `additionalProperties: false` at every level. It asks the daemon for at most 16 KiB per file and 24 KiB in all, and the whole result stays within 64 KiB: Claude Code's documentation (read 2026-12-14) sets a default limit of 25,000 tokens per MCP tool result (`MAX_MCP_OUTPUT_TOKENS`) and warns at 10,000; over the limit it saves the result to a file instead. A file that is not UTF-8 text is shown as its size and SHA-256 only. The MCP line limit becomes `agenttool.MaxInput` plus 64 KiB for the envelope, about 3.8 MiB, derived from the worst case: every byte of the command, stdin, file contents and names escaped as `\u00XX` (6 bytes for 1). A test sends the largest valid input that way through the server.
9. **`sandboxctl run --put LOCAL[:REMOTE]` and `--get REMOTE[:LOCAL]`**, repeatable. `--get` refuses to replace a local file unless `--force`, and creates files with 0644 and `O_NOFOLLOW`; statuses other than RETURNED are printed on stderr; the exit code stays the command's (125 if a local file could not be written).

## Consequences

**Good:**
- An agent can hand the sandbox a script and its data and get a report back, in one call; a suspicious script can be run and what it wrote inspected, without anything touching the host's disk on the way in (sandboxctl reads only the files named).
- The host never parses anything the guest built: no disk image, no archive, no file system. It reads a stream of bytes for paths it named, against its own caps.
- Every layer checks the same limits with the same code, so a request the CLI or the tool accepts is never refused later for its shape.

**Bad:**
- Only regular files, by exact name: no directory trees, no globs, no archives, no symbolic links. An agent that needs many files must name them, or pack them itself (`tar` is in the guest) and fetch the archive as one file.
- Binary files go in only through the CLI; through the MCP tool, inputs are text and binary outputs come back as a hash.
- A hostile guest can still make any requested path look missing or truncated, or return any bytes it likes as a file: statuses and contents are untrusted, and say so.
- `ManifestFormat` 5: every existing snapshot store must be rebuilt (`make guest snapshots`, or `scripts/macos/setup.sh` on a Mac).

**Alternatives rejected:**
- *A second disk with the files (an ext4 or tar image built on the host, or read back from the guest):* the host would parse a guest-built file system or archive after the run, a large attack surface for no gain over a byte stream.
- *A shared folder (virtio-fs):* a host folder visible to the guest, the first thing threat model T1 rules out; Firecracker has no virtio-fs anyway.
- *Streaming PutFiles:* the input fits one message; one message is simpler to bound and to check.
- *Collecting outputs after a timeout too:* the command was stopped mid-way, so its files may be half-written; the result says why nothing came back instead.
- *Persistent workspaces between calls:* a different model (checkpoint and fork), on the "Later" list.
