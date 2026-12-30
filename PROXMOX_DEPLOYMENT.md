# Reelay on Proxmox

## Topology

```mermaid
flowchart LR
    HBA["IT-mode HBA and HDDs"] --> TN["TrueNAS CE VM"]
    TN -->|"NFS · /srv/media"| VM["Debian VM · Docker Compose"]
    VM -->|"Bind /media"| Q["qBittorrent"]
    VM -->|"Bind /media"| R["Reelay · SQLite on SSD"]
    R -->|"Docker DNS · 8080"| Q
    R -->|"Torznab · 9696"| P["Prowlarr"]
    TN -->|"NFS read-only · library folders"| J["Jellyfin LXC · Intel Quick Sync"]
    J -->|"Plugin sync · LAN 7878"| R
    R -->|"Household logins and links · LAN 8096"| J
```

| Storage | Placement |
| --- | --- |
| 128 GB NVMe | Proxmox VE and host logs/configuration |
| 500 GB NVMe | TrueNAS boot disk, Debian virtual disk, Docker state, Reelay SQLite/WAL and backup staging, Jellyfin LXC root disk and metadata, transcodes, subtitles and writable virtual libraries |
| HDDs on the passed-through HBA | One TrueNAS dataset exported over NFS for downloads and playable media |
| Synology DS214se | Selected backup copies, such as SQLite snapshots, configuration and Jellyfin backups |

| Port | Access |
| --- | --- |
| TCP 8006 | Proxmox management LAN |
| TCP 22 | Debian SSH from trusted clients, including admin tunnels |
| TCP 2049 | TrueNAS NFSv4 from Debian and the Proxmox host only |
| TCP 7878 | Reelay from Jellyfin and household clients. Set the Debian VM LAN IP and use bearer auth. Prefer HTTPS at a LAN proxy for household logins. |
| TCP 8080 | qBittorrent UI, default Debian loopback. Reelay connects to `qbittorrent:8080`. |
| TCP 9696 | Prowlarr UI, default Debian loopback. Reelay connects to `prowlarr:9696` when bundled. |
| TCP/UDP 6881 | Optional inbound BitTorrent peers. Default Debian loopback. Set `TORRENT_BIND_IP` only if you intend to accept peers on that interface. |
| TCP 8096 | Jellyfin from Reelay and household clients, or the configured LAN HTTPS endpoint |

Restrict the management interfaces at the router and host firewall and leave their ports out of WAN forwarding. Docker published ports can bypass rules that only filter the host INPUT chain. Keep the two admin binds on loopback with SSH forwarding.
[Docker packet filtering and firewalls](https://docs.docker.com/engine/network/packet-filtering-firewalls/)

## 1. Create the guests

1. Install Proxmox VE on the 128 GB NVMe. Add the separate 500 GB NVMe to Proxmox as guest storage, for example an LVM-thin store named `nvme-apps`. Select devices by model and serial when setting up storage. Leave room for guest snapshots and Jellyfin metadata growth.
2. Enable Intel VT-d and the iGPU in firmware. Identify the IT-mode HBA with `lspci -nn` and verify its IOMMU group. Create a TrueNAS CE VM with a boot disk on `nvme-apps`, Q35, and a bridged NIC. Attach only the dedicated HBA under **Hardware → Add → PCI Device**. Install TrueNAS to its virtual boot disk and verify the HDD serials in TrueNAS before importing or creating the pool. Leave Intel graphics available to the Proxmox host. [Proxmox PCI passthrough](https://github.com/proxmox/pve-docs/blob/master/qm-pci-passthrough.adoc)
3. Upload the current Debian stable installer ISO. In **Create VM**, select it, allocate a 40–64 GB SCSI disk on `nvme-apps`, use VirtIO SCSI and a VirtIO NIC on the LAN bridge, and assign 2–4 vCPUs and 3 GB RAM initially. Install Debian with SSH and standard utilities. Give TrueNAS, Debian and Jellyfin static addresses or DHCP reservations. Set Proxmox startup order to TrueNAS first and Debian second. Start Jellyfin after its Proxmox host mount is verified.
4. On Debian, install `nfs-common`, `python3` and `rsync` with APT, then install Docker Engine and the Compose plugin using Docker's Debian repository instructions. Verify with `docker compose version`. The Compose file uses `depends_on.required` and long bind syntax. [Docker Engine on Debian](https://docs.docker.com/engine/install/debian/) [Compose service reference](https://docs.docker.com/reference/compose-file/services/)

## 2. Mount one dataset

1. In TrueNAS, create a single `tank/media` dataset. Use a dedicated media account with a numeric UID/GID agreed with Debian, such as `1000:1000`. Grant that identity read, write and directory traversal through the dataset and its folders. Keep root squashing and limit the NFS export to the Debian and Proxmox host IPs. Start the NFS service with NFSv4 enabled. [TrueNAS NFS shares](https://www.truenas.com/docs/scale/shares/nfs/addingnfsshares/)
2. On Debian create an empty mountpoint with no access for the media UID when the mount is absent. Run the install command before mounting it.

   ```sh
   sudo install -d -o root -g root -m 000 /srv/media
   ```

   Add this line to Debian's `/etc/fstab`, replacing `truenas.lan` and the export path with your actual values.

   ```fstab
   truenas.lan:/mnt/tank/media /srv/media nfs rw,hard,_netdev,nofail,nosuid,nodev,noexec 0 0
   ```

   ```sh
   sudo systemctl daemon-reload
   sudo mount /srv/media
   findmnt --mountpoint /srv/media --types nfs,nfs4 -o TARGET,SOURCE,FSTYPE,OPTIONS
   ```

3. As the media identity, create four ordinary directories on the mounted dataset. Replace `1000` for both UID and GID if yours differ. The successful `findmnt` must precede directory creation.

   ```sh
   findmnt -rn --mountpoint /srv/media --types nfs,nfs4 &&
     sudo -u '#1000' -g '#1000' mkdir -p /srv/media/downloads/{movies,tv} /srv/media/library/{movies,tv}
   ```

   Reelay and qBittorrent each get one bind of the entire dataset at `/media`. Grant read and traverse permissions to Jellyfin's mapped identity for the library folders and inherited contents. Check migrated files as well as new files. A Docker volume per folder, a child ZFS dataset or an extra mount under `/media` breaks the expected layout.

## 3. Prepare the Compose stack

1. Put the checkout in `/opt/reelay` on Debian's SSD. Adjust the unit below if you use another checkout or mount path. From the checkout create the configuration and SSD folders.

   ```sh
   cd /opt/reelay
   umask 077
   cp -n .env.example .env
   cp -n config.example.yaml config.yaml
   sudo install -d -m 0750 -o 1000 -g 1000 /opt/reelay/state/{reelay,qbittorrent,prowlarr}
   sudo chown 1000:1000 config.yaml
   sudo chmod 0600 config.yaml .env
   openssl rand -hex 32
   ```

   Put the generated token in `REELAY_SERVER_AUTH_TOKEN`. If migrating, copy the existing config into `config.yaml` and edit the copy. Use the existing bearer token or update the plugin to match. Keep `REELAY_DOWNLOADER_AUTOMATION_DISABLED=true` through setup and migration. A live database is opened only after the offline backup described below.
2. Confirm `database.path: /data/reelay.db` and `backup_dir: /data/backups` if scheduled backups are enabled. Set `downloader.url: http://qbittorrent:8080`, `path_mappings: []`, and the four media paths shown in `config.example.yaml`. Keep `hardlink: true`, `allow_move: false`, and a positive `downloader.min_free_space_mb`. Preserve existing category strings, indexer names and quality profiles on migrations. The indexer name stored with a release is used when Reelay needs to fetch its torrent file later.
3. Validate, build, and check storage before starting the media stack. `--check-storage` exercises both download-to-library hardlink pairs as the configured UID/GID and checks free space without opening SQLite. `config --quiet` avoids printing interpolated secrets.

   ```sh
   sudo docker compose config --quiet
   sudo docker compose build reelay
   sudo docker compose run --rm --no-deps storage-preflight
   sudo docker compose up -d qbittorrent prowlarr
   ```

   For an external Prowlarr, set `COMPOSE_PROFILES=` in `.env` and omit `prowlarr` from the last command. Configure external Torznab URLs that the Reelay container can reach.
4. From your workstation, open an SSH forwarding session. Log into qBittorrent with the temporary password printed by `sudo docker compose logs qbittorrent` and set a permanent password. Create or check the exact two Reelay categories and set their save paths. In **Downloads**, place the default save path and any incomplete-download location under `/media/downloads`. For Reelay categories, use the torrent's original structure with its own subfolder for multi-file payloads. Disable RSS auto-download rules for the migration and keep Web UI authentication enabled. Set `REELAY_DOWNLOADER_PASSWORD` in `.env`.

   ```sh
   ssh -N -L 8080:127.0.0.1:8080 -L 9696:127.0.0.1:9696 operator@reelay.lan
   ```

5. In Prowlarr configure an authorized indexer, test it, and copy its API key into `REELAY_PROWLARR_API_KEY`. Enable the matching YAML indexer entry and set its Torznab URL, for example `http://prowlarr:9696/1/api` with the actual ID. For multiple endpoints use one named YAML entry per source and `api_key_env` for each credential. Set `REELAY_METADATA_TMDB_API_KEY` separately. Reelay uses TMDB and TVmaze directly for metadata. If you have download URLs in legacy release history, keep the indexer names and verify connections to any new endpoints before selecting a stored release.
6. For a fresh install set `REELAY_BIND_IP` to the VM's LAN IP and `REELAY_DOWNLOADER_AUTOMATION_DISABLED=false` after verification. For a migration, complete queue reconciliation below first. Set up the mount-ordered systemd unit before leaving it unattended.

| Environment variables | What they control |
| --- | --- |
| `MEDIA_MOUNT`, `MEDIA_UID`, `MEDIA_GID` | Debian mount target and the shared numeric identity for Reelay and qBittorrent |
| `REELAY_CONFIG_FILE`, `REELAY_DATA_DIR`, `QBITTORRENT_CONFIG_DIR`, `PROWLARR_CONFIG_DIR` | Local SSD state/config paths on Debian |
| `REELAY_ENV_FILE` | Compose's optional override for the Reelay container env file, default `.env`. Set it in the invoking environment or Compose's interpolation env file. |
| `COMPOSE_PROFILES`, `QBITTORRENT_IMAGE`, `PROWLARR_IMAGE`, `TZ` | Bundled Prowlarr, optional tested image tags/digests, and container timezone |
| `REELAY_BIND_IP`, `REELAY_PORT`, `ADMIN_BIND_IP`, `QBITTORRENT_PORT`, `PROWLARR_PORT`, `TORRENT_BIND_IP`, `TORRENT_PORT` | Published interfaces and ports. Internal HTTP ports stay fixed. |
| `REELAY_SERVER_AUTH_TOKEN`, `REELAY_DOWNLOADER_PASSWORD`, `REELAY_PROWLARR_API_KEY`, `REELAY_METADATA_TMDB_API_KEY` | Credentials in the ignored environment file. Set YAML `downloader.username` or `REELAY_DOWNLOADER_USERNAME` if it differs from `admin`. |
| `REELAY_DOWNLOADER_AUTOMATION_DISABLED` | Staging hold for Reelay search, grabs, upgrade starts and import processing |
| `REELAY_DOWNLOADER_MIN_FREE_SPACE_MB`, `REELAY_AVAILABILITY_WEBHOOK_URL`, `REELAY_LIBRARY_POST_IMPORT_WEBHOOK` | Optional free-space and webhook settings. Keep credential-bearing URLs in the ignored environment file. |

## 4. Enforce launch order and recover storage

1. Install this unit as `/etc/systemd/system/reelay-compose.service`. Compose uses restart-on-failure for individual processes. The unit manages normal boot and the storage preflight for the complete stack.

   ```ini
   [Unit]
   Description=Reelay Compose stack
   Wants=network-online.target
   Requires=docker.service
   RequiresMountsFor=/srv/media
   BindsTo=srv-media.mount
   After=network-online.target docker.service srv-media.mount

   [Service]
   Type=oneshot
   RemainAfterExit=yes
   WorkingDirectory=/opt/reelay
   ExecStartPre=/usr/bin/findmnt -rn --mountpoint /srv/media --types nfs,nfs4
   ExecStartPre=/usr/bin/docker compose run --rm --no-deps storage-preflight
   ExecStart=/usr/bin/docker compose up -d --force-recreate storage-preflight
   ExecStart=/usr/bin/docker compose up -d
   ExecStop=/usr/bin/docker compose stop
   TimeoutStartSec=240
   TimeoutStopSec=90

   [Install]
   WantedBy=multi-user.target
   ```

2. Run `sudo systemctl daemon-reload` and `sudo systemctl enable --now reelay-compose.service`. Check `sudo systemctl status reelay-compose.service`, `sudo docker compose ps`, and **Settings → Setup checks**. Test `/api/v1/ping` without credentials and authenticated `/api/v1/health` from the LAN. Launch order is TrueNAS export, Debian mount, storage preflight, qBittorrent and optionally Prowlarr, Reelay, then Jellyfin scan and plugin sync.
3. If TrueNAS boots late, restore the export, run `sudo mount /srv/media`, and start the unit again. During a transient outage, a hard NFS mount retains its backing filesystem and in-flight I/O may wait in the kernel. Reelay holds new grabs and imports and asks qBittorrent to stop incomplete Reelay transfers on its next status check. It resumes transfers it paused after storage recovers, subject to the operator's pause setting. Transfers outside Reelay's queue remain under qBittorrent's controls. For planned maintenance, pause the queue before taking storage offline.
4. If the mount must be replaced, stop the unit, restore the exact dataset at the same host path, and start the unit. Run `sudo docker compose ps`, verify the storage checks, and inspect qBittorrent for missing files before using Force Recheck or resuming specific torrents. Avoid lazy or forced unmounts while guests or containers are using the mount.

## 5. Jellyfin LXC and plugin

1. Create an unprivileged Debian LXC with a root disk on `nvme-apps` and install the matching Jellyfin server package. On the Proxmox host, install `nfs-common` and mount the same export read-only at `/mnt/reelay-jellyfin`. Start the LXC after the host mount is available. Leave automatic LXC start off unless you add an equivalent mount dependency on the Proxmox host.

   ```sh
   install -d /mnt/reelay-jellyfin
   mount -t nfs -o ro,hard,nosuid,nodev,noexec truenas.lan:/mnt/tank/media /mnt/reelay-jellyfin
   findmnt --mountpoint /mnt/reelay-jellyfin --types nfs,nfs4
   pct set 103 -mp0 /mnt/reelay-jellyfin/library/movies,mp=/media/movies,ro=1
   pct set 103 -mp1 /mnt/reelay-jellyfin/library/tv,mp=/media/tv,ro=1
   ```

   Replace `103` with the LXC ID. Add the export to the Proxmox host's fstab with `ro,hard,_netdev,noauto,nosuid,nodev,noexec` for repeatable mounting. Give Jellyfin read/traverse via a TrueNAS ACL for its mapped UID/GID. Determine the LXC account IDs with `pct exec 103 -- id jellyfin` and check its actual LXC UID/GID mapping. A default mapping typically adds 100000 on the host. Verify effective access with `pct exec 103 -- runuser -u jellyfin -- ls /media/movies /media/tv` and check a representative file as that user.
2. Confirm `/dev/dri/renderD128` on the Proxmox host. In the LXC's **Resources → Add → Device Passthrough**, select that render node and set its GID to the LXC's `render` group ID with mode `0660`. Add `jellyfin` to that group inside the LXC, then restart Jellyfin. Select Intel Quick Sync in Jellyfin's Transcoding settings and force a transcode of a test clip to verify hardware use. [Jellyfin Intel GPU setup for Proxmox](https://jellyfin.org/docs/general/post-install/transcoding/hardware-acceleration/intel/)
3. Create playable libraries at `/media/movies` and `/media/tv`. Keep Jellyfin metadata, artwork, transcodes and downloaded subtitles on the LXC SSD. Turn off **Save subtitles into media folders** and other options that write to media folders. Configure subtitle providers and avoid scheduling the same language in both Jellyfin's native task and Reelay's Subtitles view.
4. Follow the [plugin install instructions](README.md#recommendation-plugin). Enable `recommendations.enabled` in Reelay and supply its TMDB key before running the full plugin sync. Create a writable root with `install -d -o jellyfin -g jellyfin -m 0750 /var/lib/jellyfin/reelay-virtual` inside the LXC. Set the plugin's Reelay URL to the LAN endpoint (for example `http://reelay.lan:7878`), its bearer token to match Reelay, and its virtual root to that directory. Preserve the existing plugin `ServerId` and enabled user IDs when migrating. Update `availability.jellyfin_servers` in Reelay YAML to map that ID to the actual Jellyfin LAN endpoint, for example `http://jellyfin.lan:8096`. Use a LAN address reachable by both browsers and Reelay, including any base path.
5. Run **Test connection**, sync users, and run **Sync Reelay Recommendations**. Add the two Discover library paths shown for each intended user, then restrict each Jellyfin user's access to their own Discover folders and the desired playable libraries. Test household authentication, playback links, a trial or rating, and a subtitle download.

## 6. Migrate the Windows deployment

### Preserve the old installation

1. The workspace contains `bin/reelay.exe`, `config.yaml`, `data/reelay.db`, and the Windows launcher `bin/start-local.ps1`. The UNC examples below use OLD-NAS as a placeholder for the previous NAS hostname and assume the default `reelay-tv` and `reelay-movies` category names. Confirm the actual running executable, config, working directory, environment overrides, download client profile, Jellyfin data directory and plugin configuration before the outage. The [Windows setup checklist](docs/setup-checklist.md) records the previous installation.
2. Stop and disable auto-start for the old Reelay, then stop qBittorrent and the Jellyfin instance being moved. Keep Prowlarr's old database/config and indexer/API details for reference. On a separate local disk, copy the existing database and adjacent `-wal` and `-shm` files if present, Reelay executable, config, ignored credential files, qBittorrent config and `BT_backup`, Jellyfin data/config, installed plugin and its config, and the plugin's virtual root. Record file hashes and retain this offline bundle. Never open the existing DB with the new binary before this step. Startup, `--check`, and `--backup` can apply migrations.

### Copy media and remap the Reelay database

1. Copy the downloads and library to TrueNAS using these mappings. On old shares, keep download trees out of the corresponding library copy. Inventory the source first, preserve file names and case, and compare file counts and checksums. On storage that exposes source hardlinks, copy both trees in the same hardlink-aware operation, for example a planned `rsync -aH` invocation over a common source view. With separate SMB shares, the transfer may see separate inodes. Keep both verified copies unless you can validate and recreate the original links. Use a dry run and omit deletion flags. Make a TrueNAS snapshot of the verified cutover state.

   | Old Windows/UNC prefix | Debian host directory | Reelay and qBittorrent |
   | --- | --- | --- |
   | `//OLD-NAS/Series/.reelay-downloads` | `/srv/media/downloads/tv` | `/media/downloads/tv` |
   | `//OLD-NAS/Movies/.reelay-downloads` | `/srv/media/downloads/movies` | `/media/downloads/movies` |
   | `//OLD-NAS/Series` | `/srv/media/library/tv` | `/media/library/tv` |
   | `//OLD-NAS/Movies` | `/srv/media/library/movies` | `/media/library/movies` |

2. Copy the offline bundle to a private SSD staging directory. From `/opt/reelay`, prepare an absent output DB. Supply additional `--map` pairs for any drive letters, older save paths, or other prefixes the script reports. Longest match wins. The script takes a consistent SQLite copy including any outstanding WAL, updates filesystem path columns, and checks database integrity and foreign keys before publishing it. It keeps existing IDs, preferences, requests, watchlists, histories, imported releases, categories, migrations and active grab rows. Keep historical log text as recorded.

   ```sh
   python3 scripts/migrate-media-paths.py /path/to/offline-bundle/reelay.db /path/to/staging/reelay-linux.db \
     --map '//OLD-NAS/Series/.reelay-downloads' /media/downloads/tv \
     --map '//OLD-NAS/Movies/.reelay-downloads' /media/downloads/movies \
     --map '//OLD-NAS/Series' /media/library/tv \
     --map '//OLD-NAS/Movies' /media/library/movies
   ```

3. Validate the output against the copy manifest and the printed active grabs. Keep a second untouched copy of the converted DB. With the new Reelay container stopped and the active destination absent, install the converted file as `/opt/reelay/state/reelay/reelay.db`, owned by `MEDIA_UID:MEDIA_GID`, mode `0600`. Verify with `sudo docker compose run --rm --no-deps reelay --check`. This opens and migrates the Linux copy. Keep automation disabled for the first boot. Confirm the UI shows imported titles, preferences, ratings and request history.

### Reconcile the download queue and Jellyfin

1. Preserve qBittorrent hashes and category names. Work from a copy of the resume state and start the new qBittorrent with peers blocked during reconciliation. Import a torrent only if you have the original torrent data and can map all paths, including any renamed files. Use the client to set the new location and **Force Recheck** against the copied payload while it is stopped. An alternative for a compatible client is restoring a verified copy of resume data whose paths have been translated using tooling that parses the actual resume format. Avoid string replacement in bencoded resume files or blindly copying Windows preferences.
2. Compare the active grab report with qBittorrent. Verify each hash, category, content path, and progress on the new client. Download content paths must be below the correct save directory. Recover every active hash before enabling automation. Leave automation disabled if any active hash or path remains unresolved. Resolve those entries explicitly before cutover to avoid automatic stall recovery and a duplicate grab. Imported titles without a safely transferable seeding session keep their Reelay history and new library path.
3. Restore the matching Jellyfin backup into the LXC SSD with plugin state and enabled users preserved. Confirm Jellyfin account IDs match the users shown in Reelay. Repoint the playable library paths and virtual root before scheduling sync. Jellyfin may assign new item IDs when media paths change across operating systems. Verify watched/resume state on the restored server and migrate any missing activity separately before retiring Windows. Reelay data is retained under the existing plugin server and user identities. Jellyfin plugin sync refreshes the playable catalog against the new library. [Jellyfin backup and restore](https://jellyfin.org/docs/general/administration/backup-and-restore/) [Jellyfin migration constraints](https://jellyfin.org/docs/general/administration/migrate/)
4. Keep notifications and optional post-import webhooks disconnected from production recipients on staging copies. After confirming the queue, user identities, and playable links, unblock qBittorrent peers if intended, set `REELAY_DOWNLOADER_AUTOMATION_DISABLED=false`, configure real notification destinations, and recreate Reelay with `sudo docker compose up -d reelay`. Keep Windows auto-start disabled.

### Rollback

1. Stop and disable the Debian unit and stop the new Jellyfin LXC, so neither stack can update files, the queue, or plugin history during rollback. Copy the new SSD state and take a new TrueNAS snapshot to retain any post-cutover changes.
2. Use the unchanged old media source, old executable, and offline Windows bundle. If restoring over intervening files, move them to a separate rollback directory first. Restore the DB with its matching sidecars, then the old qBittorrent and Jellyfin/plugin configuration. Keep any Linux-only requests and progress in the new backup for later reconciliation. Never point the old binary at the migrated DB.
3. Verify the old paths and matching torrent hashes before resuming the Windows stack. Retire Windows and the Synology active shares only after accepting the migration and verifying the backup copies.

## 7. Smoke test with fixtures

1. Use a scratch Reelay database, empty client profile, and synthetic video payload or a freely licensed test clip. Verify the missing-mount case before enabling the unit. With the mount present, run the storage preflight and verify hardlinked source and library files have the same device/inode with `stat -c '%d:%i %h %n' SOURCE DEST`. Leave the qBittorrent source in place.
2. In a separate test environment, set the reserve above available capacity and verify Reelay holds both new grabs and completed imports. Restore the reserve and verify the same grab progresses to imported. Interrupt the NAS connection only on a fixture setup. Restore it and check the same grab remains tracked without a second enqueue.
3. Submit a test request, check category and progress, import the fixture, run Jellyfin scan and plugin sync, and confirm the request displays playable availability. Add an unrelated stopped synthetic torrent to a foreign category and verify Reelay leaves it alone when pausing, resuming, or cancelling an owned transfer.
4. Save a snapshot from Settings or `--backup`. Restore with `--restore` against an absent SSD database path using a separate configuration or environment override. Compare request and import records. Copy selected encrypted/offline backup bundles to Synology and periodically verify a restore.
