# 5. User Guide

## 5.1 Requirements

- Windows.
- Allow the Windows Firewall prompt when SquadVoice first listens on the network.

## 5.2 Hosting

1. Start SquadVoice and click **Host**.
2. Create an invite in the invite manager. Choose:
   - expiry: 15 min, 1 h (default), or 24 h
   - uses: 1 (default) to 15
3. Click **Copy** and send the invite privately to one friend. The invite text is not displayed in the window, because it contains your IP address.
4. When a friend joins, compare the **safety code** with them over another channel (a call or a message). If the codes differ, click **Deny**.
5. Choose **Allow once**, **Allow and remember**, or **Deny**.
   - **Allow once** lasts until you restart the server.
   - **Allow and remember** saves the device on your PC, so it can join later without an invite or approval.
6. Connectivity: SquadVoice tries UPnP automatically for UDP port **7788**. If UPnP fails, forward UDP 7788 to your PC on your router.

Invites are kept only in memory. Restarting SquadVoice revokes all invites. You can also revoke invites individually in the invite manager.

Member management:

- **Remove** a remembered member: deletes the saved entry and disconnects that member.
- **Kick**: disconnects the friend and blocks that device until you restart the server. It also forgets a remembered device.
- **Lock room**: no new people can join. People already admitted in this run can reconnect.

## 5.3 Joining

1. Start SquadVoice and paste the invite from the host.
2. Click **Join**. You are placed in the waiting room. You hear nothing and nobody hears you until the host allows you.
3. Compare the safety code shown on your screen with the host's. Use a channel other than SquadVoice. If the codes differ, tell the host; the host should deny.
4. Wait for the host to allow you.

Messages you may see:

| Message | Meaning |
|---------|---------|
| Waiting | You are in the waiting room. |
| Denied | The host denied you. SquadVoice does not reconnect automatically. |
| Full | The server has no free slot. |
| Locked | The host locked the room. |
| Host unreachable, or invite expired, used, or revoked | No response from the host within 5 s. |

Saved rooms: after you join, SquadVoice saves the room. Click a saved room to rejoin without an invite. If the host's IP address changed, use a fresh invite from the host to update the room. A remembered member is admitted without approval, and the invite is not used up.

Anyone with a valid invite must still be approved by the host. Share invites only with people you trust.

## 5.4 Hotkeys

| Action | Default | Rebindable |
|--------|---------|------------|
| Push-to-talk | Mouse4 (XBUTTON1) | yes |
| Mute | Ctrl+Shift+M | yes |
| Deafen (also mutes) | Ctrl+Shift+D | yes |

- Hotkeys are read by polling the key state every 15 ms. They are not low-level input hooks and do not register system-wide hotkeys, so the game does not lose the key.
- If the game runs as administrator, run SquadVoice as administrator too. Otherwise the hotkeys do not reach the game.

## 5.5 Settings

Settings are saved to `%AppData%\SquadVoice\config.json`. Your device identity is saved to `%AppData%\SquadVoice\identity.bin`, encrypted for your Windows user account.

Available settings:

- Input and output device
- Voice quality: Low (20 kbps), Medium (28 kbps, default) or High (40 kbps). It controls what you send, applies immediately, and works with v1.0.0 clients. The host additionally sends everyone's voice to everyone else.
- Push-to-talk or voice activation. Automatic sensitivity (on by default) sets the threshold from background noise; dragging the marker switches to manual (default -45 dBFS).
- Noise suppression: **Off**, **Standard** (for steady noise such as a fan), or **AI** (default; also removes keyboard and other sudden noise). AI runs locally on your PC and adds 10 ms of delay; Standard adds 5 ms. See [03-audio-pipeline.md](03-audio-pipeline.md#331-noise-suppression-modes).
- Automatic gain control (AGC) on or off
- Master volume and mic volume
- Join, leave, and mute sounds on or off
- Hotkey bindings

Tip for noisy rooms: keep noise suppression on **AI**. For a very noisy room, use **push-to-talk**, which sends only while you hold the key.

While you are in a room, Settings shows your current upload and download rate in kbit/s and the session total.

Per-user settings in the user list: volume (0-200%) and local mute. These apply only to your own playback.

## 5.6 Mic test

The mic test lets you hear your own microphone through your output device so you can check your setup.

## 5.7 Troubleshooting

| Symptom | Cause | Action |
|---------|-------|--------|
| Friends cannot connect | UDP port 7788 is not reachable | Check that UPnP succeeded. Otherwise forward UDP 7788 on the router to the host PC. Allow SquadVoice through Windows Firewall. |
| Port forwarding impossible | Behind CGNAT (common with some mobile and ISP connections) | Use IPv6 if available, or a VPN such as Tailscale, ZeroTier, or Radmin VPN. The VPN address is included in the invite automatically. |
| "Host unreachable" or invite rejected | No response within 5 s; invite expired, used up, or revoked | Ask the host for a new invite. Check the connectivity items above. |
| Safety codes differ | Interception or a stolen invite | Deny. Ask the host for a new invite over a private channel. |
| Hotkeys do not work in the game | Game runs as administrator | Run SquadVoice as administrator. |
| Microphone silent | Wrong input device, or device lost | Select the input device in settings. After device loss SquadVoice reopens the device every 500 ms. |
| Output device changes not followed | Device is not set to Default | Set the output device to Default to follow default device changes. |
| Kicked friend cannot rejoin | Kick blocks the device until the host restarts the server | Restart the server, then send a new invite and approve. |
| Connection drops and returns | Network instability | SquadVoice reconnects automatically after 5 s of silence. Retries start at 0.5 s and are capped at 5 s. |
| Voice has gaps | Packet loss | Opus FEC and concealment fill short gaps. Sustained loss remains audible. |
| SmartScreen warning on first run | The executable is unsigned | Confirm you downloaded it from the source you trust, then continue. |

Connectivity notes:

- STUN servers are used only to learn your public IP address: `stun.cloudflare.com:3478` and `stun.l.google.com:19302`.
- Behind CGNAT, UPnP and port forwarding do not work.
- The UDP port is open only while you are hosting. The UPnP mapping is removed when the server stops.

## 5.8 Hosting with a VPN on

A full-tunnel VPN (one that sends all your traffic through the VPN) can stop friends from joining your server:

- SquadVoice's replies leave through the VPN. Friends who connect to your real address get replies from a different address and reject them.
- The VPN's own public address usually does not accept incoming connections.

Options:

- **(a)** Turn the VPN off while hosting.
- **(b)** Exclude SquadVoice from the VPN (split tunneling).
- **(c)** Let someone without a VPN host the room.

Guests can keep their VPN on.

Overlay VPNs such as Tailscale, ZeroTier, and Radmin VPN work differently. They are fine, and their address is included in the invite.

For the security design, see [07-security.md](07-security.md).

## 5.9 Using less data

- Keep **Automatic sensitivity** on (voice activation).
- Choose **Low** or **Medium** voice quality.
- Use **push-to-talk**.
- The host uses the most data (active speakers x other users), so let the person with the best connection host.

## 5.10 Packet loss and ping

- The number beside a person is that person's own connection to the host.
- Your own row shows upload and download loss separately.
- The host's ping is about 0, because the server runs on the host's PC.

To reduce loss:

- Use a wired cable instead of Wi-Fi. This matters most for the host.
- Turn off a VPN.
- Avoid heavy uploads or downloads while you are in a room.
