# 12 · Files into and out of a run

> ⏱ 15 minutes
> **After this, you can explain:** how a script and its data get into a fresh microVM and a report gets out, why the host never unpacks anything the guest made, and why a file's "status" is only the guest's word.

---

## 1. A short story

The mini-office has no door to the street and no shared cupboard with the control room: that is the whole point. But a job often comes with papers (a spreadsheet to add up, a script to try), and the answer is often a paper too.

So the operator adds a **pass-through hatch**. Before the job starts, the papers you named go in through the hatch onto the empty desk. After the job, the operator asks for papers **by name**, one by one, and counts every page that comes back. Nothing else comes through: no boxes, no folders that unfold into more folders, no "here is everything on the desk". And whatever comes back is treated like anything else from the mini-office: it may be anything at all.

## 2. The idea: named papers through a counted hatch

A run with files has two more steps in its state machine (doc 11):

```
PENDING → RESTORING → MOUNTING → PUTTING_FILES → RUNNING → GETTING_FILES → STOPPING → DONE
```

- **PUTTING_FILES.** After `/work` is mounted, the host sends one message with every input file: at most 16 files, 128 KiB each, 512 KiB in all. The agent writes each one as a **new** file under `/work`, never over an existing one and never through a symbolic link. If anything fails, the run fails and the command never starts.
- **GETTING_FILES.** Only if the command **exited by itself**. The host names the paths it wants (at most 16), and the agent answers each in order: a short header (found; missing; not a regular file, for a folder, a link or a FIFO; or an error, also for a device node or a socket, which cannot be opened) and then the bytes, in pieces of at most 32 KiB. The host checks every piece: the right path, in the right order, never more bytes than it allows (1 MiB per file, 4 MiB in all). If the command timed out, nothing is read back, and the result says why.

Three rules make the hatch safe:

1. **Names, not trees.** A name is like `data/sales.csv`: letters, digits, `.`, `_`, `-` and `/`, no `..`, no leading `/`. A bad name is refused, never "fixed".
2. **A stream of bytes, never a package.** The host never opens a disk image, a zip or a tar that the guest made. Unpacking a hostile archive is a classic way to be attacked; a counted stream of bytes for a name you chose is not.
3. **The guest's word is only the guest's word.** The guest is root in its VM, so it can replace the agent and say anything: that a file is missing when it is not, or send any bytes as `report.json`. The host labels every status it got from the guest as **guest-reported**, computes the file's SHA-256 itself, and gives the bytes only to the caller who asked, never to its logs.

## 3. Try it

Safe: they run only in a fresh microVM (after `make build snapshots`, with `bin/sandboxd serve` running in another terminal).

```sh
printf 'region,amount\nnorth,10\nsouth,20\n' > /tmp/sales.csv
bin/sandboxctl run --put /tmp/sales.csv --get total.txt:/tmp/total.txt -- \
  python3 -c 'import csv; print(sum(float(r["amount"]) for r in csv.DictReader(open("sales.csv"))), file=open("total.txt", "w"))'
cat /tmp/total.txt          # 30.0
bin/sandboxctl run -v --get nothing.txt:/tmp/nothing.txt -- true   # "nothing.txt: MISSING [guest-reported]"
```

`-v` shows the new states, and `sandboxctl ps RUN_ID` lists each file with its status and hash.

## 4. In our project

- The agent: `internal/agent/files.go` (`openat2` with `RESOLVE_BENEATH | RESOLVE_NO_SYMLINKS`, `O_NONBLOCK` so a FIFO never blocks it). The limits and the name rules every layer shares: `internal/agent/fileslimits.go`.
- The host: `internal/agentclient/files.go` checks the stream; `internal/daemon/server.go` runs the two states, sends the bytes on in the `Run` stream only, and writes `files_in` and `files_out` (names, sizes, hashes, statuses; never contents) into the audit record.
- The front ends: `sandboxctl run --put/--get` and the MCP tool's `files` and `outputs` (doc: [agents.md](../agents.md)).
- Why it is built this way: [ADR-0010](../adr/0010-files-into-and-out-of-a-run.md); the risks: [threat model](../threat-model.md), boundary 3, T6 and T14.

## 5. Check yourself

<details><summary>1. A command writes `out.txt` and then runs past its timeout. What comes back?</summary>

Nothing: outputs are read only after a command exited by itself. A stopped command may have left its file half-written. The result lists `out.txt` as NOT_COLLECTED, "the command timed out".
</details>

<details><summary>2. Why not let the guest pack `/work` into a tar file and send that back?</summary>

The host would then unpack something a hostile guest built: names like `../../.ssh/authorized_keys`, links, huge sizes. Asking for named files, one byte stream each, with the host's own caps, leaves nothing to unpack.
</details>

<details><summary>3. The result says `report.json: MISSING [guest-reported]`. Can you be sure the command did not write it?</summary>

No. The status comes from the guest's agent, which code running as root in the guest can replace. It is good evidence for an honest program, not proof against a hostile one.
</details>

## 6. New words

| Word | Meaning |
|------|---------|
| Input file / output path | A file sent into `/work` before the command / a name read back after it |
| Guest-reported | Said by the guest, so untrusted: shown, never relied on |
| Symbolic link | A file that points to another path; followed blindly, it can lead outside `/work` |
| FIFO | A "named pipe": a file that blocks whoever opens it until someone is at the other end |
| SHA-256 | A fingerprint of a file's bytes; the host computes it itself |

**Next:** 13 · policies (week 5): what a run may ask for, and how the daemon says no.
