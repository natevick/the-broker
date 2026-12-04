# Root-owned agent CLI tools and their updates

`rwx`, `gog` and `himalaya` receive injected credentials (`RWX_ACCESS_TOKEN`, Google and mail credentials). Until 2026-10-19 they were owned by `agent`, so the agent could replace a binary and capture the next injected token. `deploy/install-tool-updates.sh` replaces each with a **fresh** root-owned copy of a verified release (`--pin`), so even a write handle the agent held on the old file points at a discarded inode. Changing the owner in place would not have been enough.

`host/agent-tool-update` then runs daily as root (`deploy/agent-tool-update.{service,timer}`, sandboxed):

- It reads each tool's GitHub releases (`rwx-cloud/cli`, `openclaw/gogcli`, `pimalaya/himalaya`) and takes the newest stable release (tag exactly `vX.Y.Z`, not draft or prerelease) **within the installed major version**. A major jump is held and logged until `--allow-major <tool>`. A 0.x minor jump is taken but logged, because flags that policy rules match can change.
- Every download must match the asset's published GitHub `sha256` digest. From an archive it takes exactly one regular file with the tool's name; nothing is extracted to disk.
- The new binary's `--version` runs **as `nobody`**, never as root, with no stdin and in its own session, and must match the release tag. Files are written with `O_EXCL|O_NOFOLLOW`, fsynced, and swapped in atomically.
- When there is no update, it checks the on-disk file against a root-only record (`/var/lib/agent-tool-update/state.json`) and, if that is missing or differs, against the release for the installed version. A mismatch is reinstalled from the verified release.
- If a binary exists but its version can't be read (a busy or broken file), it refuses rather than guessing; `--pin tool=X.Y.Z` installs an exact verified release without running the old file.

Logs: `journalctl -u agent-tool-update`. Dry run: `sudo systemd-run --wait --pipe -p ProtectSystem=strict -p ReadWritePaths=/usr/local/bin -p PrivateTmp=yes /usr/local/sbin/agent-tool-update --dry-run`.
