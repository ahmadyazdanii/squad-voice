# 12. The private relay (`squadvoice-relay`)

`squadvoice-relay` is a small Linux program that a host runs on a VPS so that the room does not depend on the host's home connection (no port to open at home, CGNAT and VPNs stop mattering, and the home upload is no longer multiplied by the number of members). It is the same forwarder as the host's own PC runs, plus admission control. The design and its reasons are in [11-e2e-and-relay.md](11-e2e-and-relay.md); the wire formats are in [02-protocol.md](02-protocol.md) (section 2.13). This chapter is about the relay itself; the app's side is in 11.15.

## 12.1 What it is and what it never does

- **One owner, one or more rooms.** The device that claims a relay is its owner. The first room is the one the claim makes; the owner can add further rooms, up to the limit of 12.6 (8 by default). Each room is open while the owner is away: remembered members can join and talk under that room's rules.
- **Silent.** Without the relay address (its public key) nothing is answered and no curve operation runs. With the address but without a valid credential, nothing is answered either. A port scan sees a UDP port that does not answer, which it cannot tell from a filtered one.
- **Blind.** The relay forwards sealed packets. It holds no content key and sees no plaintext and no room name, and the forwarder package does not even link the end-to-end code (a test enforces it). It verifies the owner's signed documents with the owner's public key only.
- **Owner only.** Invites, approvals, kicks, mutes, rules and the member registry are controlled by messages from the owner's own session; from anyone else they are dropped. The owner alone can also create, delete and list further rooms, over a separate manage session that nobody else gets any answer to (14.5). The app's screens for rooms are in 5.15 of the user guide and 14.15.

What an operator can see: IP addresses, connection times, member count, pseudonymous keys, the names of remembered members and of people allowed once, packet sizes and timing (see the threat model in 11.3). With several rooms, the operator sees all of them, each by its key (14.3).

## 12.2 Install with one command (recommended)

`install-relay.sh` installs the relay on a fresh server, and manages it once it is installed (update, status, new claim code, logs, restart, uninstall). It is published with every release and is the same script that is in the repository under `scripts/`.

**Requirements**

- Linux on x86_64 (AMD64). Other architectures are not supported.
- Root: run it with `sudo`.
- systemd for the systemd method (most distributions have it). Without systemd only the Docker method works.
- Docker is optional. If you choose the Docker method and it is not installed, the script offers to install it from your distribution's packages (apt, dnf, yum or zypper). It never runs third-party install scripts.
- `curl` or `wget`. Other missing tools are offered for install the same way.

**Install**

```sh
curl -fsSL https://github.com/ahmadyazdanii/squad-voice/releases/latest/download/install-relay.sh | sudo bash
```

or, with wget:

```sh
wget -qO- https://github.com/ahmadyazdanii/squad-voice/releases/latest/download/install-relay.sh | sudo bash
```

To inspect the script first (recommended), download it and the checksums of the same release, verify, read, and then run it:

```sh
curl -fsSLO https://github.com/ahmadyazdanii/squad-voice/releases/latest/download/install-relay.sh
curl -fsSLO https://github.com/ahmadyazdanii/squad-voice/releases/latest/download/SHA256SUMS.txt
sha256sum -c SHA256SUMS.txt --ignore-missing
less install-relay.sh
sudo bash install-relay.sh
```

**Choose how the relay runs**

- **systemd (recommended).** The relay runs as a hardened service under its own unprivileged user, `squadvoice-relay`, with its data in `/var/lib/squadvoice-relay`. It is the lighter choice and needs no Docker. The script checks the downloaded binary against the release checksums.
- **Docker.** The relay runs from the published image in a container, with a Docker volume for its data. Docker publishes the relay's port itself, so Docker's ports are reachable even when ufw or firewalld would block them.

**What it asks**

1. **How the relay should run**: systemd (the default) or Docker.
2. **Missing tools**: it offers to install them from your distribution's packages.
3. **Public address**: the script detects the public IPv4 and IPv6 addresses on the interfaces and proposes them. On a server behind NAT, where no public address is on the interfaces, type the public IP or name yourself. Members connect to this address.
4. **UDP port**: default `7788` (1024 to 65535).
5. **Plan**: it shows the method, address, port and paths, and asks to continue. The relay is not installed or configured before you confirm (only the missing tools you agreed to in step 2 come earlier).
6. **Firewall** (during the install, after you confirmed): if firewalld is running, it opens the UDP port permanently. Otherwise, if ufw is installed, it opens the UDP port for IPv4 and IPv6. If ufw is installed but off, it asks before turning ufw on, and allows SSH first so that you are not locked out. On apt systems it offers to install ufw if it is missing.

If `gh` is installed and you do not pass `--yes`, the script also offers `gh attestation verify` after the checksum.

Re-using data: if the relay already has data, the script keeps it (same address and key) and does not ask for a new claim code.

If a systemd relay and a Docker container both exist, the script warns that they cannot share the UDP port and asks which one to manage (with `--yes` or no terminal, `--method` is required). A fresh install with the other method already present warns the same way and asks whether to continue.

**The result**

The script prints the **relay address** (starts with `SQR1-`) and a **claim code**, and it shows them on the terminal only: it never writes them to a file or a log. In the app, click **Add a relay** on the home screen, paste both, and follow section 12.5 (Claim). The claim code works once, for 10 minutes.

Remember the cloud firewall. If your provider has a firewall or security group, it must allow the UDP port too.

**Run it again: the menu**

When the relay is already installed, the script shows a menu (in a terminal):

1. Update to the latest release (data kept)
2. Status
3. Show relay address
4. New claim code / new owner (forgets the current owner; members must join again with new invites)
5. Live logs (Ctrl+C returns to the menu)
6. Restart
7. Uninstall
0. Quit

Without a terminal, or with `--yes`, and no action, it only prints the status.

**Options**

| Flag | What it does |
|---|---|
| `--update` | updates the installed relay; data is kept |
| `--status` | shows the relay status |
| `--reset-owner` | forgets the owner and prints a new claim code. It asks first unless `--yes` is given |
| `--uninstall` | removes the service or container; data is kept unless `--purge` |
| `--purge` | with `--uninstall`: also deletes the data (relay key, owner, and so on) |
| `--method systemd\|docker` | how to run the relay (default: ask; with `--yes`, systemd). It also picks which one to manage when both exist |
| `--yes`, `-y` | accept the defaults and do not ask. Where there is no default (the public address, on a server with no public address on its interfaces) it asks, or stops without a terminal, so give `--public` |
| `--version vX.Y.Z` | install this release instead of the latest |
| `--binary PATH` | systemd: install this local file instead of downloading it. For offline use or CI. The checksum is **not** checked |
| `--image REF` | docker: use this image instead of `ghcr.io/ahmadyazdanii/squadvoice-relay:<version>`. Not pulled if it exists locally |
| `--public HOST[,...]` | the public IP(s) or name that members reach the relay at |
| `--port N` | the UDP port (default 7788, 1024 or higher) |
| `--no-firewall` | do not touch the host firewall |
| `-h`, `--help` | show the help text |

Only one action (`--update`, `--status`, `--reset-owner`, `--uninstall`) can be given at a time.

**Examples**

```sh
# Fresh install, systemd, no questions
sudo bash install-relay.sh --yes --public 203.0.113.5

# Fresh install, Docker, no questions
sudo bash install-relay.sh --method docker --yes --public 203.0.113.5

# Update to the latest release (data kept)
sudo bash install-relay.sh --update --yes

# Show the status
sudo bash install-relay.sh --status

# Remove the service or container, keep the data
sudo bash install-relay.sh --uninstall --yes

# Remove the service or container and delete the data (cannot be undone)
sudo bash install-relay.sh --uninstall --purge
```

Data is never deleted without typing `delete` (or passing `--purge`). With `--uninstall` the script asks you to type `delete` to erase the data, and by default it keeps it.

## 12.3 Manual install: binary

The steps below are the manual alternative to 12.2. They do the same things by hand.

1. Download `squadvoice-relay-linux-amd64` from the release page and check it against `SHA256SUMS.txt` (`sha256sum -c SHA256SUMS.txt --ignore-missing`). Then check the provenance attestation, which proves that the GitHub release workflow of this repository built the file: `gh attestation verify squadvoice-relay-linux-amd64 -R ahmadyazdanii/squad-voice`. A checksum from the same release page does not help if that page is compromised; the attestation does not depend on the page. Put the file at `/usr/local/bin/squadvoice-relay` and `chmod 755` it.
2. Create an unprivileged user: `sudo useradd --system --home /var/lib/squadvoice-relay --shell /usr/sbin/nologin squadvoice-relay`.
3. Create the state directory: `sudo install -d -m 700 -o squadvoice-relay /var/lib/squadvoice-relay`.
4. Initialise (as that user): `sudo -u squadvoice-relay squadvoice-relay init --public YOUR.PUBLIC.IP` (use `host:port` for another port, a comma separated list for IPv4 and IPv6, or a name that resolves now). It prints the **relay address** (`SQR1-...`) and a **claim code**.
5. Open the UDP port in the firewall (default 7788): `sudo ufw allow 7788/udp`, or the equivalent in your provider's panel. If you turn ufw on, allow SSH before `sudo ufw enable` (`sudo ufw allow 22/tcp`, or the port your SSH server uses), or the firewall cuts off your own connection.
6. Install the service, `/etc/systemd/system/squadvoice-relay.service`:

```ini
[Unit]
Description=SquadVoice private relay
After=network-online.target
Wants=network-online.target

[Service]
User=squadvoice-relay
ExecStart=/usr/local/bin/squadvoice-relay run --data /var/lib/squadvoice-relay
Restart=on-failure
RestartSec=2
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
ReadWritePaths=/var/lib/squadvoice-relay
AmbientCapabilities=
CapabilityBoundingSet=
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
SystemCallFilter=@system-service
SystemCallArchitectures=native
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
RestrictNamespaces=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
MemoryMax=512M
UMask=0077

[Install]
WantedBy=multi-user.target
```

The directives from `CapabilityBoundingSet=` on are the hardening of the unit: they drop the capabilities, limit the socket families and system calls, and cap the memory.

`sudo systemctl enable --now squadvoice-relay`. Stopping the service (SIGTERM) sends every session a goodbye (Bye reason 5, "relay stopped"): the apps of the room reconnect by themselves when the service is back.

## 12.4 Manual install: Docker

The manual alternative to 12.2 with the Docker method.

```sh
docker volume create squadvoice-relay
docker run --rm -v squadvoice-relay:/var/lib/squadvoice-relay ghcr.io/ahmadyazdanii/squadvoice-relay init --public YOUR.PUBLIC.IP
docker run -d --name squadvoice-relay --restart unless-stopped -p 7788:7788/udp \
  --read-only --cap-drop ALL --security-opt no-new-privileges \
  -v squadvoice-relay:/var/lib/squadvoice-relay ghcr.io/ahmadyazdanii/squadvoice-relay run
```

The image is `distroless/static`, runs as user 65532 and holds only the binary. `--read-only`, `--cap-drop ALL` and `--security-opt no-new-privileges` make the container's own file system read-only and drop its capabilities. The volume `/var/lib/squadvoice-relay` is the only state. Use `docker exec squadvoice-relay /usr/local/bin/squadvoice-relay status` to look at it. Images are tagged with the version and `latest` (stable releases only).

## 12.5 Claim

In the app click **Add a relay** on the home screen (or **Settings → Hosting → Add a relay**), paste the **Relay address** and the **Claim code**, optionally give it a **Name**, and click **Claim** (it can take up to 20 seconds). The address and the code fields show dots; the code leaves the field when you click **Claim** and is never saved. If the app says "The relay did not answer", the address or the code is wrong, the code expired or was used, or the relay is not reachable: the relay stays silent in all those cases. Then **Enter** on the room in the relay's card starts the room on it. The claim code is single use and valid for **10 minutes**; the relay never stores the code, only a key and a hash derived from it. The app opens a claim session, sends its signing key and a room ID, and the relay stores the device as owner. From then on the relay accepts the owner only by its device key. **Settings → Hosting → Private relays** has **Rename** and **Remove**; removing only forgets the relay in the app, and `reset-owner` is what frees it. If the code expired or was lost, `squadvoice-relay reset-owner` makes a new one.

## 12.6 Commands

| Command | What it does |
|---|---|
| `init --public HOST[:PORT][,...] [--port 7788] [--data DIR]` | creates the relay key, prints the `SQR1` address and a claim code. Refuses a directory that is initialised |
| `run [--data DIR] [--listen :7788] [--max-members 16] [--max-rooms 8] [--max-mbps N] [--log-ips]` | runs the relay until SIGINT or SIGTERM. `--max-rooms` (1 to 32, the first room included; 8 by default) limits how many rooms the relay holds (14). Lowering it removes no room: rooms that exist are still served, but the owner cannot create more than the limit. `--max-members` applies to each room |
| `address [--data DIR]` | prints the relay address again |
| `reset-owner [--data DIR]` | forgets the owner and everything that belongs to the owner (registry, rules, invites, guest passes, and every further room, 14.4), closes the room of a running relay within a second or two, and prints a new claim code. It waits up to 5 s for a running relay to confirm that it has no owner. If the relay does not confirm, it prints a warning that the old owner may still be in control until the service is restarted, and exits with code 3 |
| `status [--data DIR]` | initialised, owner set, claim pending, registry and rules versions, invites, guest passes, and (for a running relay) members, waiting, owner connected. Shows no key, code, secret or address. Read only |
| `version` | the version and the protocol version |

The data directory defaults to `/var/lib/squadvoice-relay`. `reset-owner` works on the files, so it also works when the relay is not running and when the saved state is damaged.

A running relay that has an owner and cannot read its claim file closes its room (it cannot tell whether the file asks it to forget the owner). It stays closed until it is restarted after the data directory has been checked.

## 12.7 What is stored

`--data` (mode 0700; every file 0600, written atomically):

| File | Content |
|---|---|
| `relay.key` | the relay's X25519 private key |
| `config.json` | the public addresses, the port, the `SQR1` address |
| `owner.json` | the owner's public keys and room ID |
| `claim.json` | a pending claim, as values derived from the code (a key and a hash; never the code itself), and a reset flag |
| `registry.sig`, `rules.sig` | the newest owner-signed registry and rules |
| `invites.json` | active invites, **secrets included** (they only open the waiting room, never content) |
| `passes.json` | active guest passes (signed) and the IDs of ended ones |
| `status.json` | counts written by a running relay for `status` |
| `rooms/<32 random hex>/` | one directory per room after the first (14.4), mode 0700: `room.key` (that room's private key), `room.json` (room ID, capacity, a hash of the owner's keys) and its own `registry.sig`, `rules.sig`, `invites.json`, `passes.json` |
| `retired.json` | the IDs of deleted rooms, so that none is used again |

The files above `rooms/` belong to the first room, as before. A damaged or unexpected entry under `rooms/` also makes the relay refuse to start.

Never content and never a room's name. The registry and the passes do hold the names of remembered members and of people allowed once, which the owner signs into the registry and the guest passes (7.10). **A damaged or inconsistent file makes the relay refuse to start with a clear error**; it never replaces state with an empty one, because an empty state is an unclaimed relay that the next holder of the claim code could take. Fix or restore the file, or run `reset-owner` on purpose.

**Backup:** copy the whole directory while the relay is stopped (or at least `relay.key`, `owner.json`, `registry.sig`, `rules.sig`, `invites.json`, `passes.json`, `config.json`, and `rooms/` and `retired.json` where they exist). Without `relay.key` a restored relay has a new address and every invite and saved room must be replaced.

## 12.8 Limits

| Limit | Value |
|---|---|
| Members | 16 at most in each room. `--max-members N` lowers it (2 to 16; any other value is refused). While the owner is away one place stays free for the owner |
| Rooms on one relay | 8 by default, the first room included; `--max-rooms` sets 1 to 32 (see 12.6). Each room has its own members, invites and rules |
| Remembered members in the registry | 64 |
| Invites | 32 active |
| Guest passes | 64 active; the newest 1024 ended IDs are remembered |
| Waiting room | 4 people, 2 minutes each; a waiting person may send at most 256 pairwise datagrams or 128 KB |
| Handshakes | Inits with a valid mac2 (the sender has proved its address): 5 per second per source address (burst 10), 500 per second in total. Inits without one share 20 per second (burst 50); beyond that a busy relay answers with a cookie reply (2.5.3). 8 unconfirmed sessions of people who are not approved |
| Per member | the packet rates of 2.8 and the pacer of the screen share video |
| Total bandwidth | `--max-mbps N` caps what the relay sends; when it is used up, video and music are dropped first, then voice |
| Owner messages | 100 per second, documents at most 7 chunks |

Invalid packets are dropped before any expensive work (mac1 first). A holder of the relay address can still make the relay do one handshake attempt within the handshake limits.

## 12.9 Logs

To stderr (journal or `docker logs`): start, stop, claim, owner connected and away, registry and rules versions accepted, member counts, and a status line every 5 minutes. **No names, no keys, no content, and no IP addresses unless `--log-ips`**, which adds the source address of each accepted handshake.

## 12.10 Upgrade, uninstall

- **Upgrade:** run `sudo bash install-relay.sh --update` (or choose **Update** in the menu, 12.2). It downloads the new release, checks its checksum, replaces the binary or image, restarts, and puts the previous one back if the new one does not start. Data is kept. Manual upgrade (replace the binary or pull the image, then restart) works as well. The state stays; sessions reconnect. Check `--status` (or `version`/`status`) afterwards. A protocol change is announced in the release notes: a relay and the apps must speak the same protocol version (an app of another version is told to update).
- **Uninstall:** `sudo bash install-relay.sh --uninstall` removes the service (or container) and the binary, and closes the firewall rule it opened. With Docker it also offers to remove the image (not asked with `--yes`). Data is kept unless you type `delete` when asked, or pass `--purge`: typing `delete` removes the Docker volume, or `/var/lib/squadvoice-relay` and the `squadvoice-relay` user for systemd. The manual equivalent is `systemctl disable --now squadvoice-relay`, removing the unit and the binary, and deleting `/var/lib/squadvoice-relay` (or the volume). Deleting the data ends the relay for good; the owner's app removes the saved relay.
- **Lost or replaced owner device:** `reset-owner` (or **New claim code / new owner** in the script's menu), then claim again. Members must join again with new invites. `reset-owner` also removes every further room of the relay, so a new owner never inherits one (14.4).
- **Several rooms and the update.** The room that the relay held before the update is the first room. It keeps its address, members, invites and rules, and there is no migration step (14.4). Further rooms are kept in `rooms/` (12.7).
- **Going back to an older relay.** The first room still runs (14.4). A relay of 2.1.x has no rooms and ignores `rooms/` and `retired.json`, so the further rooms stay on disk and are not served until a newer relay runs on the same data directory again.

### 12.10.1 Versions of the app and the relay

- Keep the app and the relay on the same version 2 release.
- Read the release notes before you upgrade. When a release changes what the relay stores, the notes say what to do (usually a `reset-owner` and a new claim).

## 12.11 Threat model in short

See 11.3. In addition: the relay address alone cannot claim the relay (it needs the claim code, which is single use and expires); a leaked invite only opens the waiting room while the owner is connected and still needs the owner's approval; a compromised relay can drop traffic and see metadata but cannot read content, add a member, or forge a registry, rules or guest pass (it holds no owner signing key). A malicious relay can keep showing an older, validly signed registry to a member who never saw a newer one, and can let an allowed-once guest back in after the guest left (11.11).
