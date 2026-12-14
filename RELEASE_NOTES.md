# Tree Client 3.1.0

## What's new

- **Tree Client now updates itself.** When a signed release is published, the launcher offers it on start: release notes, size, and a real download with speed, percentage and time left.
- **Update now** downloads, checks the SHA-256 against the signed manifest, swaps the launcher, and reopens on the new build by itself.
- **Later** skips that version until the next release; Settings → Updates → **Check for updates** always works.
- **Automatic rollback.** If a new build does not start, the previous launcher is put back and reopened. The old file is kept as `TreeClient.exe.bak` for one boot.
- Instances, worlds, mods, accounts, servers and settings live outside the install folder and are never touched by an update.
- Release manifests are Ed25519-signed, so a tampered or unofficial update is refused before anything is downloaded.

## Notes

- Nothing to do after updating. Everything keeps working where it was.
- If the launcher ever fails to start after an update, rename `TreeClient.exe.bak` back over `TreeClient.exe`.
