# internal/writeguard

Port of `src/writeguard.ts`: the write boundary. `ResolveDest`, `TouchesBoundary`,
`CheckWritePath`, `CommandTouchesBoundary` and `ParseAllowRoots`, plus `Replace`, which puts an
approved write in place. `renderDiff` lives in `internal/textdiff`.

## Files

| File | Holds |
|---|---|
| `writeguard.go` | the shared logic; paths follow `path.resolve`/`path.join` (`filepath.Clean`), strings are WTF-8 and go through `jscompat.ToUTF8` before a file system call, as Node does |
| `flyio.go` | which argument of a `flyio ssh console` is the remote command |
| `identity.go` | links and other names of a protected folder, on both systems |
| `replace.go` | the write itself, inside a folder opened without following any link |
| `host_linux.go` | `deniedRoots` is TypeScript's list, `fold` is the identity, no path aliases |
| `host_darwin.go` | the macOS names, case folding and path aliases below |

## Behaviour kept from TypeScript

- An allow root of `/` allows only `/` itself (`t.startsWith(r + "/")`), so it can never open a write.
- A deny always beats an allow: boundary roots, the `.ssh`, `.gnupg`, `.claude`, `.config/op`,
  `.config/gh`, `.config/systemd` and `systemd` segments, and the file names (`*.env`,
  `policy.yaml`, `grants.json`, `settings.json`, `.credentials.json`).
- `ResolveDest` follows symlinks through the parent directory and realpaths an existing file; a
  dangling link counts as a new file (`existsSync` follows links), so it is replaced, not followed.
- `CommandTouchesBoundary` checks each argument both lexically and by realpath, expands `~` and
  `~name`, and treats the cwd as one more argument.
- The command that `flyio ssh console -C <command>` runs on the remote machine is not a local path,
  so that one argument is skipped (`flyio.go`). Anything but one plain `-C <command>`,
  `--command <command>` or `--command=<command>` is checked in full.

## Links into protected folders (both systems)

Stricter than TypeScript, decided by the operator on 2026-12-22. TypeScript allows the first two forms.

- A file that does not exist yet, reached through a link: with `link -> /etc`, `link/new` is refused.
- `..` after a link: with `link -> /etc/ssh`, `link/../sudoers` is refused. An argument is checked
  as written, with its links followed, and, when it holds a `..`, as the kernel resolves it: links
  before `..`, then the missing components appended. `~/`, `~name/` and relative arguments keep
  their unresolved form for that.
- A folder is recognised by identity as well as by name. Each deny root, the broker directory
  included, is an anchor: the identity (`os.SameFile`) of its deepest existing ancestor plus the
  folded missing tail. A path is inside when one of its prefixes has that identity and the rest
  starts with the tail. So a broker directory that is itself a link is guarded under its real name.
  A broker directory of `/` is not anchored, so it matches what it does in TypeScript.
- Up to 255 links are followed, more than either kernel allows.
- Where the daemon cannot look (a directory it cannot search, a symlink loop), the path is judged
  by its name, as TypeScript does.
- The check runs before the command does. A link changed between the two is not seen; the command
  runs as the runner, which holds nothing.

## Writes

- `CheckWritePath` gets a path that `ResolveDest` has resolved, so it compares prefixes without
  following links. The daemon resolves and checks again after the approval, and refuses when the
  path no longer leads to the file that was approved.
- `Replace` opens the folder one component at a time with `O_NOFOLLOW`, then creates, writes and
  renames relative to that handle. A folder swapped for a link after the check fails the write.
  The folder needs search permission only (`O_PATH` on Linux, `O_SEARCH` on macOS).

## macOS

One file has more spellings here.

- Anchors also cover the firmlinks under `/System/Volumes/Data`.
- A first segment of `.vol`, `.nofollow` or `.resolve` is a boundary. They are special only at `/`,
  so deeper in a path they are ordinary names.
- `/System/Volumes/Data/usr` is its own directory, not `/usr`, and holds the real `/usr/local`,
  `/usr/libexec/cups` and `/usr/share/snmp`, so it is a deny root.
- Deny names are compared after NFD and full case folding, as APFS compares them, so `.ßh` is
  `.ssh` and `.conﬁg` is `.config`.
- `/private/etc`, `/var/root` and `/private/var/root` are deny roots too.
- Allow roots compare exactly, so an alias spelling of an allow root allows only that spelling.

`test/diff` lists the 11 cases that differ, the same on both systems. `links_test.go` runs on both;
`writeguard_darwin_test.go` fails for the Linux version of `host_darwin.go`. See Decisions for the operator (T7) in `docs/migration/GO-STUBS.md`.

## Regex inventory

One pattern: `/^~([^/]+)(\/.*)?$/` in `commandTouchesBoundary`. It sees the same strings under
code points and UTF-16 units (`.` stops at CR, LF, U+2028 and U+2029 in both).
