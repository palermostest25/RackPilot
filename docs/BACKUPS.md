# Backups and offline recovery

## Before an incident

Sign in as owner over a trusted connection. Open **Backups**, choose a unique single-line passphrase of at least 12 characters (maximum 1024 bytes), download the encrypted backup, then select the downloaded file and validate it with the same passphrase. Store the file off the controller and keep the passphrase in a separate password manager. Repeat after changing credentials and before upgrades. Test recovery on a disconnected disposable controller. Never start two controllers against the same fleet.

Validation authenticates the entire archive and opens a private working copy. It checks SQLite integrity, foreign keys, migration history, the expected schema, decryption of every vault entry and preparation of a disarmed restore. It cannot verify that remote passwords still work, that a destination volume is mounted, or that devices are in a safe state. The running database stays untouched.

| Copy | Contents and protection |
| --- | --- |
| Portable encrypted backup | SQLite snapshot including accounts, credentials, inventory, history and the master key. Version 1 uses Argon2id (32 MiB, three passes, one lane, random 16-byte salt), then AES-256-GCM with a random nonce and authenticated format header. |
| Automatic local snapshots | SQLite files under `backups/` on the data volume. Defaults are every 24 hours and 14 copies. Vault entries remain encrypted. Other data, including account hashes and sessions, is sensitive. Save the matching key separately. |
| Redacted export | Selected configuration for review and import. Full recovery requires a backup. |

Portable files are limited to 128 MiB including encryption overhead. Allow space for the SQLite working copy and journal, plus RAM for the file, cryptography and web transfer. Near the limit a small controller or container may run out of memory. Keep a stopped, access-controlled copy of the whole data volume and the matching external credential before maintenance, particularly for larger databases. Preserve file permissions and include the hidden marker. Snapshots on the same disk cannot protect against loss of that disk.

## Restore a portable file

Use a trusted archive and a controller version that supports its schema. Downgrades require a pre-upgrade backup. Confirm the correct writable local volume, adequate space, and the installed service identity. Existing volume markers are preserved. The CLI also accepts a clean, empty directory and creates its marker. A missing mount can look like an empty directory. On a dedicated mount, verify its UUID and add `-require-mount` to the restore command.

Disarm automation, wait for jobs to settle and export the current state if possible. Stop only RackPilot. Keep NUT, PiKVM and other protection running. The following Bash examples use a hidden passphrase prompt and standard input. Avoid shell tracing and credentials in command arguments.

### Native systemd

Adjust the data path for the installation. Start with a downloaded archive named `rackpilot.backup` in the current directory.

```bash
sudo systemctl stop rackpilot
sudo install -o rackpilot -g rackpilot -m 0600 rackpilot.backup /var/lib/rackpilot/recovery.backup
sudo -v
systemd-ask-password 'Backup passphrase' | sudo -n -u rackpilot /opt/rackpilot/current/rackpilot \
  -data /var/lib/rackpilot -restore /var/lib/rackpilot/recovery.backup
```

Only after successful restore, run `sudo systemctl start rackpilot` and check `sudo systemctl status rackpilot`.

### Generated Docker Compose installation

From the Compose directory, using the generated service UID and data bind mount, run

```bash
sudo docker compose stop rackpilot
sudo install -o 8787 -g 8787 -m 0600 rackpilot.backup ./data/recovery.backup
sudo -v
systemd-ask-password 'Backup passphrase' | sudo -n docker compose run --rm -T --no-deps rackpilot \
  -data /data -restore /data/recovery.backup
```

Only after successful restore, run `sudo docker compose up -d rackpilot` and check `sudo docker compose logs --tail 50 rackpilot`.

Both procedures require a stopped controller and exclusive access to `.rackpilot.lock`. A restored controller starts with global automation disarmed. Active jobs are aborted, browser sessions and one-time enrollment and action tokens are cleared, and a restore audit record is added. Sign in with the account from the backup. Review users, approved agents, credentials and any revocations since the backup. Check actual guest and host state, UPS freshness, pending overrides, schedules and outlet mappings before dry-running and deliberately rearming. Remove the temporary encrypted copy from the data directory after verifying recovery.

## Rollback and interruption

Restore stages the database and key on the destination filesystem. A private `rollback-*` directory holds previous files, including any SQLite sidecars. This requires local hard-link support. The switch is atomic from the controller's perspective. A durable `.restore-pending` journal prevents startup during the multi-file replacement. An ordinary replacement failure attempts immediate rollback. After interruption keep the service stopped and repeat the restore with a verified archive. The CLI first checks the archive, then recovers any pending rollback before installing the new copy. Never remove the journal to force startup. If recovery fails, preserve the entire volume for diagnosis.

To undo a successful restore, repeat the offline procedure with the encrypted backup taken just before it. If only a local rollback set survives, preserve the original and copy the entire matching set to a separate empty, private recovery directory. Include the marker, database, key and any WAL or journal files. For an automatic snapshot, copy its matching marker and key and name the snapshot `rackpilot.db` in the empty directory. Use mode 0600 for the key and database and the controller's ownership. Never combine a database with another snapshot's sidecars. Test the copy with the matching controller version on an isolated host with no route to devices or agents. Raw copies may still be armed and contain live sessions. Export a portable backup there and use the offline restore above to disarm and invalidate sessions before reconnecting.

Keep rollback directories private. They may contain both the key and database. Retain them until recovery is confirmed and remove obsolete copies under your retention policy. After a crash, inspect leftover private staging directories while the controller is stopped. Preserve any files associated with an outstanding restore journal.

## Lost keys

The normal key is `master.key`, a private mode-0600 file. A systemd credential named `rackpilot-master-key` takes precedence. Back it up separately if used. Ensure the service receives the key matching the archive before restarting. A restore run outside systemd may see different credentials from the service.

With a portable archive and its passphrase, restore the included key and database together. Without the passphrase, create a fresh archive from a working installation. Without a matching key or usable portable archive, encrypted credentials cannot be recovered. Preserve damaged state separately, initialize a new volume, import a redacted configuration if available and re-enter credentials. Never initialize over an existing database or bypass storage checks.
