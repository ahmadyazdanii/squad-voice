# 5. User Guide

## 5.1 Requirements

- Windows 10 or 11, 64-bit.
- The private relay needs a Linux x86_64 server (12.2).
- Allow the Windows Firewall prompt when SquadVoice first listens on the network.

## 5.2 Hosting

1. Start SquadVoice. The home screen lists **My rooms**: a card for each of your relays with all its rooms, and the card **This PC**. Press **Enter** on a room, or **Start** on **This PC**. To make a room, press **+ New room** (5.2.1). The room you used last is marked **Last used**.
2. Click the crown button at the top right of the room to open the **host panel**, and click **Create invite** there. Choose:
   - expiry: 15 minutes, 1 hour (default), or 24 hours
   - uses: 1 (default) to 15
3. Click **Create & copy**. The invite is copied to the clipboard (the message "Invite copied to clipboard" appears), and you send it privately to one friend. The invite text is not displayed in the window, because it contains your IP address.
4. When a friend joins, compare the **safety code** with them over another channel (a call or a message). The code is made from both devices' keys, so nobody on the way (not even your own program's relay part) can change it. If the codes differ, click **Deny**.
5. A card with the person's name and safety code appears at the top of the home screen. Choose **Allow**, **Allow once**, or **Deny**. The crown button shows an amber number while people wait.
   - **Allow once** lasts **until the person leaves**: a short network drop or an update restart of either side does not end it, but after the person chooses **Leave**, closes the app, or stays away for more than 2 minutes, they need a new invite and your approval again. (Before version 2 it lasted until you restarted the server.)
   - **Allow** saves the device on your PC, so it can join later without an invite or approval.
6. Connectivity (a room on this PC): the first time, SquadVoice asks whether it may ask your router to open the UDP port (default **7788**) for you (see 5.2.2). If you say no, or the router refuses, forward UDP 7788 to your PC on your router yourself. A room on a relay needs no port at home.

Everything people say, share or play, and everyone's names, are encrypted end to end between the people in the room: your own program relays the packets but cannot read them. You can read a screen share only if you watch it. (You still see who talks when, and every guest sees your IP address.) Invites to a room on your PC are kept only in memory. Restarting SquadVoice revokes them, except an in-app update restart (**Update now**), which keeps them (see 5.14). A relay stores the invites to its rooms, so they survive a restart (see 12.7). You can also revoke invites individually in the list of active invites in the host panel.

The **host panel** is a full page of the room window, with a back arrow (or **Esc**) to return to the room. The voice buttons stay at the bottom. It has four cards: **Invite friends**, **Room** (the lock), **Remembered devices** and, last, **Network** (a room on this PC) or **Relay** (a room on a relay). Its **Room settings** row opens **Settings → Hosting**, where the room rules are. Each remembered device has the switch **Can join without me** (see 5.2.6).

![The host panel of a room on a relay](images/host-relay.png)

### 5.2.1 New room: where should it live?

**+ New room** opens a page with the places a room can live. The one you used last is chosen.

![The New room page](images/host-choice.png)

- **This PC.** Free and simple. The room is open while you are in it. Guests can see your home IP address; a port is opened on your router if you allow it (5.2.2); it does not work behind a full-tunnel VPN (5.8) or at a provider that shares one address between customers (CGNAT). Press **Start**.
- **A private relay.** The room stays open for remembered friends, also when you are away. Nobody sees your home IP address except the relay. Choose one of your relays, type a name and press **Create room**, or press **Add a relay** (5.2.3). The risk, in one line: whoever runs the server sees who is connected and when, and their IP addresses, but not what is said, shared or written.

The place you start or enter is remembered as the "last used" one. If it has been removed, nothing is marked and no other room takes its place.

### 5.2.2 The router port

The first time you host on this PC, before the room starts, SquadVoice asks **May SquadVoice ask your router to open a port?**

![The question about the router port](images/port-question.png)

- **Allow** lets SquadVoice ask your router (with PCP, NAT-PMP or UPnP, whichever your router speaks) to send one UDP port to this PC. It is done only while you host, and removed when you stop. Only your own router is asked.
- **Not now** means no, and nothing is sent to the router. Hosting starts after either answer. You can change your mind in **Settings → Hosting → Open a port on the router**, also while you host; it takes effect at once and does not interrupt the room. A saved answer is never asked again, and an update restart never waits for a question (a question not yet answered counts as no).

If the router gave a different port than your own (because another device already uses it), invites carry the port it gave. SquadVoice never overwrites a mapping that belongs to another device. If the router restarts and forgets the port, the **Network** card says so and SquadVoice looks for the router again.

**Use a random port** (Settings → Hosting, off by default) picks one port from 20000 to 59999 once and keeps it, so saved rooms keep working; switching it off goes back to 7788. It applies the next time you host.

The **Network** card of the host panel tells what happened: the router opened the port (and by which protocol), is still being asked, refused, or forgot the port; and it warns about two problems:

![A warning about CGNAT](images/host-cgnat.png)

- **CGNAT or a second router.** The address your router reports is a private or shared one (for example 100.64.x.x), so nobody outside can reach it. Host on a private relay, or use an overlay VPN such as Tailscale.
- **A VPN.** The router's address differs from the one the internet sees, so your traffic seems to go through a VPN. Turn it off while hosting, or use a relay.

### 5.2.3 Hosting on a private relay

A relay is a small server program (`squadvoice-relay`, see [12-relay.md](12-relay.md)) that you or a friend run on a VPS. You claim it once, then host on it.

1. Set up the relay (12.2, or by hand: 12.3 or 12.4). On a Linux x86_64 server, the quickest way is this one command, run as root:

   ```sh
   curl -fsSL https://github.com/ahmadyazdanii/squad-voice/releases/latest/download/install-relay.sh | sudo bash
   ```

   It prints its **address** (starts with `SQR1-`) and a **claim code**.
2. In SquadVoice, press **Add a relay** below **My rooms** (or on the **New room** page, or in **Settings → Hosting**).
3. Paste the **Relay address** and the **Claim code** (the **Paste** buttons read your clipboard), and give it a **Name** if you like. Both fields show dots, because the address holds the relay's IP address. Click **Claim**. It can take up to 20 seconds.

![Add a relay](images/add-relay.png)

If it does not work, the page shows the reason in the words of SquadVoice. The relay says nothing when the address or the code is wrong, expired or used up, so the message lists all of those:

![A failed claim](images/add-relay-error.png)

The claim code is used once. It leaves the field when you click **Claim** and is never saved, logged or shown again; the address is never put in a message either. After the claim the relay is in your list. Its card appears on the home screen; press **Enter** to start a room on it. Invites then carry the relay's address, and nobody's home port is opened.

**Settings → Hosting** lists your relays. **Rename** changes the name. **Remove** asks first and only removes the relay from this app: it does not erase anything on the server (run `squadvoice-relay reset-owner` there for that; with the installer, `sudo bash install-relay.sh --reset-owner`, or the menu's **New claim code / new owner**). A relay you host on now cannot be removed.

![Settings, Hosting](images/settings-hosting.png)

### 5.2.4 Moving your room to a relay

If your room is on this PC and you want it on a relay, claim the relay, then use **Settings → Hosting → Move my room to a relay → Move here**. Friends who are connected now, or who connect to this PC later, learn the new place by themselves: their saved room changes to the relay, keeps its name and its place in the list, and keeps their volume settings for each person. They need no new invite and no new approval if you remembered them. The row says **Active** while the move is announced; **Stop** ends it. When your friends have moved, host on the relay. People you allowed only once get no move: they need a new invite.

### 5.2.5 When the owner is away

A room on a relay stays open for the people you remembered, also when you are not there. They see the line **This room is open without its owner. New people can join only when they are back.** Nobody can be let in as a new person while you are away, and nobody can be removed or muted for everyone; each person can still mute someone for themselves. You see **hosting on <relay name>** under the room title. When you leave a room on a relay, SquadVoice tells you once that the room stays open for remembered friends.

![A room without its owner](images/owner-away.png)

### 5.2.6 Can join without me

Each remembered device has the switch **Can join without me** (on by default). On a relay it decides whether that person may join while you are away; with it off they wait until you are back. On this PC it has no effect (the room is closed when you are not there), but the setting is kept for when you move to a relay.

Member management:

- **Remove** a remembered member: in the host panel, under **Remembered devices**. It deletes the saved entry and disconnects that member.
- **Remove from room** (kick): click the person's row in the room list, then **Remove from room** under **As host**, and click it again to confirm. It disconnects the friend and blocks that device until you restart the server. It also forgets a remembered device.
- **Lock room**: the switch in the host panel. No new people can join. People already admitted in this run can reconnect.
- **Mute for everyone**: in the same person sheet, under **As host**. The person cannot unmute themselves; their row says "Muted by you", and theirs says "Muted by host".

## 5.3 Joining

1. Start SquadVoice and paste the invite from the host.
2. Click **Join**. You are placed in the waiting room. You hear nothing and nobody hears you until the host allows you.
3. Compare the safety code shown on your screen with the host's. Use a channel other than SquadVoice. If the codes differ, tell the host; the host should deny.
4. Wait for the host to allow you.

Messages you may see:

| Message | Meaning |
|---------|---------|
| Waiting | You are in the waiting room. |
| The host denied your request to join. | The host denied you. SquadVoice does not reconnect automatically. |
| The room is full. | The room has no free slot. |
| The host has locked the room. | The host locked the room. |
| Could not reach the host. The host may be offline, or the invite expired, was used up, or was revoked. | No response from the host within 5 s. |
| That invite is not valid. | The invite is wrong, or it was revoked. |
| You were removed from the room by the host. | The host removed you from the room. |
| The host closed the room. | The host closed the room. |
| "This room uses a different version of SquadVoice than yours. Update SquadVoice to join (the host may need to update too)." | You and the host run different protocol versions (everyone must run version 2 or later; older versions cannot join). Update, or ask the host to. |
| "That invite is from an older version of SquadVoice. Ask the host to update the app and send you a new invite." | The invite starts with `SQ1-`. Invites of version 2 start with `SQ2-` and are longer. |

Friends' rooms: after you join, SquadVoice saves the room and lists it under **Friends' rooms** on the home screen. A room that lives on a relay says **Relay** in front of the time you last joined it; it can be joined also when the owner is not there. Press **Join** there to come back without an invite. A room you saved with an older version still works: the host introduces itself over the saved key the first time you rejoin and the room is saved again with that, as long as the host has remembered you (a person who was only allowed once needs a new invite). If the host's IP address changed, use a fresh invite from the host to update the room. A remembered member is admitted without approval, and the invite is not used up.

Anyone with a valid invite must still be approved by the host. Share invites only with people you trust.

### The room screen

From top to bottom:

- **The header**: the room name and how many people are here ("6 here", and "· hosting" for the host, or "· hosting on" the relay's name). On the right are buttons for sharing your screen, playing music, the crown for the host panel (host only) and Settings.
- **The room list**: one plain row per person, with their name (a star marks the host), what they do (**Speaking**, **Muted**, their ping and so on) and small signs on the right. Messages and, for the host, join requests are at the top of the list. The list scrolls when the room is long.
- **The music strip**: while music plays, a strip with the cover, the title and who plays it sits above the voice buttons. See 5.12.
- **The voice buttons**: **Deafen**, the big microphone button and **Leave**.

Click another person's row to open their **sheet**. Under **For you** it has their volume (0-200%), **Watch screen** while they share, and **Mute for me**. The host also has **As host**: **Mute for everyone**, **Stop their screen share**, **Stop their music** and **Remove from room**. Close the sheet with **Esc**, the close button, or a click outside it.

![A person's sheet](images/user-sheet.png)

## 5.4 Hotkeys

| Action | Default | Rebindable |
|--------|---------|------------|
| Push-to-talk | Mouse4 (XBUTTON1) | yes |
| Mute | Ctrl+Shift+M | yes |
| Deafen (also mutes) | Ctrl+Shift+D | yes |
| Start or stop screen sharing | not set | yes |

Change hotkeys under **Settings → Shortcuts**.

- Hotkeys are read by polling the key state every 15 ms. They are not low-level input hooks and do not register system-wide hotkeys, so the game does not lose the key.
- If the game runs as administrator, run SquadVoice as administrator too. Otherwise the hotkeys do not reach the game.

## 5.5 Settings

Settings are saved to `%AppData%\SquadVoice\config.json`. Your device identity is saved to `%AppData%\SquadVoice\identity.bin`, encrypted for your Windows user account.

Open **Settings** from the gear button at the top right of the home screen or of a room. It opens on a home list with a search field at the top. **Profile** comes first, then three groups:

- **Voice**: **Microphone** and **Speakers**
- **Sharing**: **Screen share** and **Music player**
- **App**: **Shortcuts**, **Hosting**, **Data usage** and **General**

![The settings list](images/settings.png)

Click a row to open its page. Each page is a list of settings:

- **Profile**: **Your name**, the name your friends see in a room. It is saved as you type. If you change it while you are in a room, the others see the new name the next time you enter a room. An empty name becomes **Player**.
- **Microphone**:
  - A live level meter with a marker for the sensitivity threshold. **Automatic sensitivity** (on by default) sets the threshold from background noise; dragging the marker switches it to manual (default -45 dBFS).
  - **Hear yourself**: a mic test that plays your microphone through your output device, so you can check your setup.
  - Input device and microphone volume.
  - **Noise removal**: **Off**, **Standard** (for steady noise such as a fan), or **AI** (default; also removes keyboard and other sudden noise). AI runs locally on your PC and adds 10 ms of delay; Standard adds 5 ms. See [03-audio-pipeline.md](03-audio-pipeline.md#331-noise-suppression-modes).
  - **Echo cancellation**: **Auto** (default), **On** or **Off**. It removes what your PC plays (other people's voices, music, game sound from the speakers) from your microphone, so the others do not hear it echoed back. On **Auto** it is on for speakers and off for headphones and headsets. The line under it shows what is happening now: **Active (speakers)**, **Active**, **Off (headphones)**, **Off (headset)** or **Off**. While it is active, a second line under that shows the figures of the canceller:
    - **Echo reduced by N dB**: how much quieter your sent voice is than your microphone while only the others are heard. **No echo heard yet** means there is no such moment yet, or less than 1 dB.
    - **delay N ms**: the delay between what your PC plays and your microphone was found. **delay not found** means it is not known yet.
    - **reference N dB**: the level of what your PC plays (shown when it is audible). **no reference** means the sound of your output is not being read.
    - **N reference gaps**: how often that reading ran short. It is a count, shown after the first gap.

  To check the setting in a real room: talk with others on speakers, then look at the second line. A reduction of several dB and a found delay show that it works. If it still says **No echo heard yet** or **delay not found** while others hear an echo, see the troubleshooting table.

  It adds 10 ms of delay while active. For about 1 s after you switch to speakers (or change the output device), voice activation does not open for sound while the others are heard, so their echo does not get through. The start of your own words in that moment may be cut. Push to talk is not affected. The canceller needs a few seconds of speech to adapt fully.

  Double talk: when the other person talks over you on speakers, your voice is attenuated more (several dB) to keep their echo out. With headphones this does not happen. With headphones, keep **Auto** or **Off**. See [03-audio-pipeline.md](03-audio-pipeline.md#332-echo-cancellation).
  - **Automatic gain** on or off.
  - **Sending**: **Voice activation** or **Push to talk** (with the push-to-talk key). Voice quality is Low (20 kbps), Medium (28 kbps, default) or High (40 kbps) (codec rate). It controls what you send and applies immediately. The host additionally sends everyone's voice to everyone else.
- **Speakers**: output device and the **Everyone** volume.
- **Screen share**: quality **Auto**, **Low**, **Medium** or **High**; **Show cursor**; **Hide SquadVoice from the share**; and **Share sound** (see section 5.11).
- **Music player**: **Lower music while people talk** (on by default), and the music quality: **Low** (96 kbit/s), **Normal** (128) or **High** (320). See section 5.12.
- **Shortcuts**: the hotkeys for **Mute**, **Deafen**, **Share screen** and push-to-talk (see section 5.4).
- **Hosting**: **Open a port on the router** and **Use a random port** (5.2.2), the UDP port and public address, **Private relays** (add, rename, remove) and **Move my room to a relay** (5.2.3, 5.2.4). While you host a room, **Room rules** is also here: who can share screen, who can play music, and the video upload limit (see "Host settings" in section 5.11 and section 5.12).
- **Data usage**: a table of the voice, screen share, music and total rates, with the session totals (see below).
- **General**: **Updates** (see section 5.14), keep running in the tray when closed, and notification sounds (join, leave, mute and join-request sounds).

Search: type in the search field, for example "noise". Matching settings are listed; click one to open its page with that setting highlighted. **Esc** clears the search, then goes back.

The crown in the room header has a **Room settings** row that opens **Settings → Hosting**.

Tip for noisy rooms: keep **Noise removal** on **AI**. For a very noisy room, use **push-to-talk**, which sends only while you hold the key.

**Data usage** is a page of Settings, in the **App** group. In a room, it shows a table with four rows: **Voice**, **Screen share**, **Music**, and **Total**. Each row shows the current upload and download rate and the session totals. The Screen share row shows dashes until video is sent or received. As the host, the voice and screen you relay for others are included. Outside a room, the page asks you to join or host a room.

Per-user settings in the person's sheet (click their row): volume (0-200%) and **Mute for me**. These apply only to your own playback.

## 5.6 Mic test

The mic test lets you hear your own microphone through your output device so you can check your setup. Start it under **Settings → Microphone → Hear yourself**.

## 5.7 Troubleshooting

| Symptom | Cause | Action |
|---------|-------|--------|
| Friends cannot connect | UDP port 7788 is not reachable | Look at the **Network** card of the host panel: it says whether the router opened the port. If you answered **Not now**, or the router refused, forward UDP 7788 on the router to the host PC (or allow the port in **Settings → Hosting**). Allow SquadVoice through Windows Firewall. |
| Port forwarding impossible | Behind CGNAT (common with some mobile and ISP connections); the **Network** card says so | Host on a private relay (5.2.3), use IPv6 if available, or use a VPN such as Tailscale, ZeroTier, or Radmin VPN. The VPN address is included in the invite automatically. |
| "The relay did not answer" when adding a relay | Wrong address or claim code, a used or expired code (10 minutes), or the relay is not running or not reachable | Check the address and the code, and that the UDP port of the relay is open. `squadvoice-relay reset-owner` makes a new code (12.6, or 12.10). |
| "Could not reach the host" or invite rejected | No response within 5 s; invite expired, used up, or revoked | Ask the host for a new invite. Check the connectivity items above. |
| Safety codes differ | Interception or a stolen invite | Deny. Ask the host for a new invite over a private channel. |
| Hotkeys do not work in the game | Game runs as administrator | Run SquadVoice as administrator. |
| Microphone silent | Wrong input device, or device lost | Select the input device in **Settings → Microphone**. After device loss SquadVoice reopens the device every 500 ms. |
| Others hear an echo of their own speakers | Echo cancellation is **Off**, or the status says **Off (headphones)** or **Off (headset)** while you use speakers (Windows reports the output as headphones or a headset) | Set **Settings → Microphone → Echo cancellation** to **Auto** or **On**. Talk for a few seconds so it can adapt. Then read the second line under the setting: **no reference** means the output is not being read (check the output device, and that audio plays); **delay not found** means the delay is not locked yet (talk for a few seconds, and keep the speakers playing); **No echo heard yet** after a few seconds of others talking means the echo is not reaching the canceller (check that the speakers are the output device). **N reference gaps** growing during a call also means the output is not being read reliably. Very loud or distorting speakers are only partly covered. |
| Output device changes not followed | Device is not set to Default | Set the output device to Default to follow default device changes. |
| Kicked friend cannot rejoin | Kick blocks the device until the host restarts the server | Restart the server, then send a new invite and approve. |
| Connection drops and returns | Network instability | SquadVoice reconnects automatically after 5 s of silence. Retries start at 0.5 s and are capped at 5 s. |
| Voice has gaps | Packet loss | Opus FEC and concealment fill short gaps. Sustained loss remains audible. |
| The share icon is dimmed | The host does not allow you to share, or two people already share | Click the icon to see the reason, or ask the host. |
| "Two people are already sharing" | Two people share at once, the maximum | Wait until one of them stops |
| Shared picture is black in a game | The game runs in exclusive full-screen | Run the game in borderless windowed mode |
| Screen sharing does not work on Windows N | The Media Feature Pack is missing | Install the Media Feature Pack for Windows N |
| "Poor connection" in a viewer window | Loss or a slow connection | The sharer lowers the quality on its own. A wired connection helps |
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
- **(c)** Let someone without a VPN host the room, or host on a private relay (5.2.3): the relay is the only address friends use.

Guests can keep their VPN on.

Overlay VPNs such as Tailscale, ZeroTier, and Radmin VPN work differently. They are fine, and their address is included in the invite.

For the security design, see [07-security.md](07-security.md).

## 5.9 Using less data

- Keep **Automatic sensitivity** on (voice activation).
- Choose **Low** or **Medium** voice quality.
- Use **push-to-talk**.
- The host uses the most data (active speakers x other users), so let the person with the best connection host. A room on a private relay moves the host's upload off the PC: the relay forwards the packets instead.
- Watch the **Data usage** page (**Settings → Data usage**) to see your rates.

## 5.10 Packet loss and ping

- The number beside a person is that person's own connection to the host.
- Your own row shows upload and download loss separately, under your name.
- In a room on this PC, the host's ping is about 0, because the server runs on the host's PC. In a room on a relay, everyone, the owner included, connects to the relay, so the ping is to the relay.

To reduce loss:

- Use a wired cable instead of Wi-Fi. This matters most for the host.
- Turn off a VPN.
- Avoid heavy uploads or downloads while you are in a room.

## 5.11 Screen sharing

Screen sharing sends one window or one monitor to the room as video. It is a secondary feature. Sound is off by default; you can choose to share it (see "Share sound" below). Up to two people can share at once, and you can watch up to two shares at once.

Requirements:

- Windows. On Windows N editions, install the Media Feature Pack first.

### Start a share

1. Click the screen icon in the room header, just left of the settings gear.
2. In the picker, choose **Windows** to share one window, or **Screens** to share a whole monitor. Select the source in the grid. Each card shows a preview of the window or screen. A window with no preview shows its program icon. Previews are made on your PC only while the picker is open. They are never saved or sent.
3. Choose a quality: **Auto**, **Low**, **Medium**, or **High**. See "Data use" below.
4. Turn **Show cursor** on or off. When it is on, others see your mouse pointer.
5. On the **Screens** tab, turn **Hide SquadVoice from the share** on or off. It is on by default. See "Privacy indicators" below. The option is not shown on the **Windows** tab, because a shared window never contains SquadVoice's windows.
6. Turn **Share sound** on if you want the others to hear it. It is off by default and is saved when you change it. On the **Windows** tab only the sound of that app is sent. On the **Screens** tab the sound of your whole computer is sent, **without SquadVoice**: the voices of the room are not sent back, so there is no echo. Sound needs Windows 10 version 2004 or newer; on an older Windows the option is greyed out and says so.
7. Click **Start sharing**.

While you share, the icon becomes a red pill. It shows a breathing red dot, the word **LIVE**, and an eye with the number of viewers.

### Pause and stop

- Click the pill while you share to open the status panel. It shows the picture size, frame rate, kbit/s, the number of viewers, the encoder in use, and whether the sound is on or off.
- **Pause** stops the picture. The pill turns amber and reads **Paused**. Viewers see "Paused". Click **Resume** to continue.
- **Stop sharing** in the status panel, the tray menu, or the share hotkey ends the share.
- The share also ends if the window you share is closed.

The share hotkey is not set by default. You can set it in **Settings → Shortcuts**. It works like this:

1. If you are sharing, it stops the share.
2. Otherwise, if you chose a source since SquadVoice started and that source still exists, it starts sharing that source.
3. Otherwise, it opens the picker.

### Privacy indicators

- Nothing starts on its own. A share starts only when you click **Start sharing** or press the hotkey.
- While you share, the header shows the red LIVE pill, and the tray tooltip ends with "Sharing screen".
- Windows draws a yellow border around the window or monitor you share. SquadVoice leaves it on on purpose, so you always see what is being shared.
- Sound is captured only when **Share sound** was on when you started. With it off nothing of your computer's sound is captured. If the sound is on, the status panel says "Sound: On". Pausing the share also stops the sound, and a long silence sends nothing.
- When you share a whole screen and **Hide SquadVoice from the share** is on (the default), SquadVoice's own windows (the main window and the viewer windows) are not part of the picture you share. Turn the option off in the picker or in **Settings → Screen share** if you want them to show. Changing it in Settings takes effect at once, also during a share.
- SquadVoice hides its windows only while you share a whole screen. At all other times, for example when you do not share or when you share a single window, SquadVoice looks like any other program, and PrintScreen, the Snipping Tool, OBS, and Discord can capture it normally.
- SquadVoice does not save the source you chose when it closes.

### Watch a share

- A sharer shows a **LIVE** chip on the right of their row in the room list.
- A small speaker next to the chip means that share has sound.
- Click the chip to open the viewer window. Click it again to close the window and stop watching. A filled chip means you are watching.
- An eye icon next to a name means that person is watching a share.
- Nothing is decoded until you watch a share.
- A share is encrypted with a key that its sharer gives **only to the people who watch it**. Pressing Watch asks the sharer for the key, which takes a moment. Nobody else in the room (the host included) can see or hear a share they do not watch. When someone stops watching, the sharer changes the key and sends a new picture, so the person who left cannot see anything after that.

The viewer window has these controls:

- Move the mouse or press a key to show the top bar. It shows the name, the picture size, frame rate, and kbit/s, and buttons for fullscreen and close. When the share has sound it also has a speaker button and a volume slider (0 to 200%). The button mutes that share only; the slider does not change anyone's voice. SquadVoice remembers both for each sharer. If you deafen yourself you hear no share sound either. The top bar hides after 2 s without activity.
- Double-click the picture, or press **F11**, to switch fullscreen on or off. Press **Esc** to leave fullscreen.
- The message "Waiting for picture…" shows until the first picture arrives. "Paused" shows while the sharer is paused. "Poor connection" appears at the bottom when pictures stop arriving or loss goes on that could not be repaired.
- "Stopped sharing" shows when the share ends. The window then closes after 3 s.

### Data use

- Sound adds about 96 kbit/s per viewer (64 kbit/s on a weak connection), and nothing while it is silent for a second or more.
- You upload one copy of the picture to each viewer. With two viewers, a share at **High** can use up to 8 Mbit/s of upload.
- The upper limits per viewer are:
  - **High**: up to 4 Mbit/s, at 1080p and 30 fps at most.
  - **Medium**: up to 2 Mbit/s, at 720p and 30 fps at most.
  - **Low**: up to 1 Mbit/s, at 720p and 15 fps at most.
  - **Auto**: up to 4 Mbit/s. It starts at about 1.5 Mbit/s and changes the size and frame rate to suit your connection.
- On a weak connection, the sharer lowers the resolution, the frame rate, and the bitrate on its own.
- The host can set a limit on the total video upload. See "Host settings" below.

### Tips for games

- Run the game in **borderless windowed** mode to share it. In exclusive full-screen mode, the shared picture can be black.
- Sharing uses some CPU and upload. A lower quality uses less of both.

### Host settings

These settings appear under **Settings → Hosting → Room rules**, while you host a room.

- **Who can share screen**: **Everyone** (default), **Only me**, or **Nobody**. Changing it to **Only me** or **Nobody** ends the shares of other people at once.
- **Video upload limit (Mbit/s)**: **Auto** (default, no fixed limit), 3, 6, 10, or 20. This limits the total video your PC sends for all viewers together. With a 10 Mbit/s limit and four viewers, each viewer gets at most 2.5 Mbit/s.
- **Stop someone's share**: click the row of the person in the room list. While they share, **Stop their screen share** appears under **As host** in their sheet. The sharer sees "The host stopped your screen share."

## 5.12 Music player

Play the sound of one app (Spotify, a browser tab with YouTube or SoundCloud, a desktop player) to everyone in the room, like putting music on in the room. The room shows it as a member named **Music player**. It needs Windows 10 version 2004 or newer on the PC that plays. Anyone can listen.

### Play music

1. Start the music in your app first.
2. Click the music note button at the top of the room, next to the share button.
3. Pick the app. Apps that are playing sound now are marked "Playing now". The button with the circular arrow refreshes the list.
4. Choose the quality: **Low** (96 kbit/s, saves data), **Normal** (128, the default, good for most music) or **High** (320, the best sound; it needs a good connection). All are stereo. The host uploads one copy of the music for each listener, so High costs the host 320 kbit/s per listener.
5. Click **Start music**.

Only the sound of the app you picked is sent. Nothing else on your PC is captured, and neither is your microphone. You do not hear the Music player yourself (you hear the app directly, so there is no echo). When you pause the app, nothing is sent until it plays again.

One person plays at a time. While somebody does, the music button is dimmed and says who plays.

### The music strip

While music plays, a strip sits right above the voice buttons. It shows the album cover when the app gives one, the track title with small bars, and the line "Artist · Sara's Spotify" (for the player: "your Spotify"). The bars move while sound flows and rest when it is paused. If the app does not report a track, you see only the app's name.

- **Listeners**: click the speaker button to open the volume row above the strip. Its button mutes the music for you only, and the slider sets its volume from 0 to 200 %. Click the speaker again to close the row. Both settings are remembered for each host. A muted Music player also stops using your download.
- **The player**: the strip has buttons for the previous track, pause or play, the next track, and **stop** (the red one). They need an app that shows up in the Windows media controls. The strip has a thin blue border while you play. The tray menu has **Stop music** too, and the tray tooltip says "Playing music".
- **The host** can stop anyone's music with the red stop button in the opened volume row, or with **Stop their music** in the player's sheet.

Deafening yourself silences the Music player like everyone else.

### Lower music while people talk

Under **Settings → Music player**, **Lower music while people talk** (on by default) makes the music quieter within a moment whenever somebody speaks, and brings it back about 0.6 s after they stop.

### Host settings

Under **Settings → Hosting → Room rules**, **Who can play music**: **Everyone** (default), **Only me** or **Nobody**. Changing it stops the music of a person who is no longer allowed. A person you muted for everyone cannot play.

### Data use

Music has its own row on the **Settings → Data usage** page. About 130 kbit/s up for the player at Normal quality (96 at Low, 320 at High) and the same down for each listener while music plays; a host relays the music to every listener, so the host uploads one copy per listener. Quality **Low** uses the least.

### Responsibility

You are responsible for what you play to the room. Respect the terms of the service you play from and the copyright of the music.

## 5.13 Tray icon

The SquadVoice icon in the notification area shows your state at a glance. The badge sits in the bottom-right corner of the icon. If the icon is hidden, drag it out of the overflow (^) menu of the taskbar. The tooltip names the same state in words. The first item below that applies is the one shown.

| Icon | Meaning |
| --- | --- |
| Plain icon | You are not in a room. |
| Amber ring | Connecting, waiting for the host, or reconnecting. |
| Red octagon with a crossed microphone | The host muted you for everyone. You cannot unmute yourself. |
| Red circle with crossed headphones | You are deafened. |
| Red circle with a crossed microphone | You are muted. |
| Green frame and green dot | You are talking. Your voice is being sent (voice activation above the threshold, or the push-to-talk key held). |
| Green dot | You are in a room and not talking. In push-to-talk mode with the key up, this is the normal state, not "muted". |

While you share your screen, a small red dot appears in the top-left corner. It is shown together with the green dot or the green frame. When a mute or deafen badge, or the amber ring, is shown, the red dot is left out, but the tooltip still ends with "Sharing screen".

The talking frame appears after you have talked for about 0.15 s and goes away after about 0.4 s of silence, so the icon does not flicker.

Right-click the icon for the menu. **Restart to update** appears when an update is ready (see section 5.14). **Mute** and **Deafen** show a checkmark while they are on. **Stop sharing** appears while you share, and **Stop music** while you play music. While you play music the tooltip ends with "Playing music".


## 5.14 Updates

SquadVoice checks GitHub for a new version about every 6 hours (30 seconds after it starts, the first time). You can turn this off, or check by hand, in **Settings > General > Updates**. Only github.com is contacted. Nothing is installed without you.

When an update is ready:

- **Not in a room**: a banner on the home screen says "SquadVoice 1.4.0 is ready". Press **Restart to update**.
- **In a room**: a dot appears on the settings gear and the room shows "Update ready". Press **Update now** to restart at once, or **After I leave** to install it when you leave the room (or, if you quit from the tray, the next start is the new version).
- The tray menu has **Restart to update**.

What happens to your call:

- **You are a guest and press Update now.** The app restarts, shows "Updating… rejoining", and puts you back in the room by itself. The host does not have to approve you again, also if you were only allowed once. Your mute and deafen are kept (if the saved state cannot be read, you come back muted). Your screen share and music come back on the same window or display and app if they are still there; otherwise a notice says they stopped, and you start them again. Windows you were watching reopen if the sharer is still sharing.
- **You are the host and press Update now.** The room stays: the others see "Host is updating — reconnecting…" for a few seconds, then come back without new invites and without asking you again. Invites, the lock, host mutes, the sharing and music rules and the people allowed once who are still in the room are kept. Everybody gets new encryption keys after the restart; you do not notice it. Your mute and deafen are kept too. Your own screen share and music come back if their targets are still there; otherwise a notice says they stopped, and you start them again. If the host's sharing rules refuse your share, the notice gives the host's reason. If the room lives on a private relay, the app hosts it again on the same relay, and the room stays open meanwhile.

The update is checked against a signature that is built into the app before it is installed, and the new program is tested before it replaces the old one. If anything goes wrong, nothing is changed and the app says why. The previous program stays next to the new one as `SquadVoice.exe.old` for a minute, then it is deleted. If the new version does not start at all, rename `SquadVoice.exe.old` back to `SquadVoice.exe`.

If SquadVoice lives in a folder you cannot write to (for example Program Files), it cannot replace itself. It then shows **Open page**, which opens the release page so you can download the new version yourself.

## 5.15 Several rooms on one relay

A relay can hold several rooms, for example one for your family and one for your team. Each room has its own members, invites, remembered devices and rules. The rooms are fully separate: a person who was not invited to a room cannot see that it exists, cannot enter it, and gets nothing from it. Being a member of one room gives nothing in another. The design is in [14-rooms.md](14-rooms.md).

What you need:

- The relay and your app must both be version 2.2 or newer.
- Guests can use version 2.1.x. They can join any room with an ordinary invite, but they do not see room names. A guest on 2.1.x who is waiting while you enter that room again may not be listed there until they join again.

The home screen shows every relay with its rooms, this PC and your friends' rooms:

![The home screen](images/home.png)

### Make a room

1. Press **+ New room**, or the **⋯** button of a relay and **New room here**.
2. Choose the relay, type a name and press **Create room**. The people in the room see this name. The relay never sees it. The home screen comes back with the new room's sheet open.
3. Every room of a relay has its own row with **Enter** (or **Finish** or **Delete**). The **⋯** button of a row opens the room's sheet: enter, invite, rename and delete.

The first room of a relay is the room that was there when you claimed it. It cannot be deleted (see **Delete** below).

### Enter and switch

- **Enter** starts the room. You can be in one room at a time. To go to another room, leave the room you are in first (**Leave**), then enter the other one.
- The room you enter is remembered. Its row says **Last used** and it has the filled **Enter** button.

### Invite to a room

Open the room's sheet (**⋯**) and press **Create invite**. The dialog is titled **Invite to <room name>**, so you can see which room the invite is for. The invite is copied to the clipboard and never shown, because it contains the relay's address. Send it privately. Each person still needs your approval. While the relay is not connected, the button is off and the sheet says **You can invite when the relay is connected.**

The invites in the host panel belong to the room you are in. Invites made for a room you are not in can be listed and revoked only when you enter that room.

### Answering requests from any room

Requests from all your rooms, including rooms you are not in, appear in one list at the top of the home screen. Each card names the room it is for: **<name> wants to join <room name>**. Check the safety code with the person as usual, then choose:

- **Allow**: the device is remembered in that room (see 5.2, step 5).
- **Allow once**: the person can join until they leave, as in 5.2.
- **Deny**: the person is refused.

Only the first card has buttons, and the others wait behind it (**+N more waiting**). For the first 0.7 seconds after a card appears, its buttons take no click, so a double click cannot answer it by accident. After you choose **Allow** or **Allow once**, the card says **Letting them in. This can take up to 45 seconds.** After **Deny**, it says **Refusing…**.

A request is also announced in a tray balloon, **<name> wants to join <room name>**, when the SquadVoice window is minimized or closed. Requests are only announced while SquadVoice is running.

### Rename a room

In the room's sheet (**⋯**), click **Rename**, type the new name, and click **Save**. **Cancel** keeps the old one. Two rooms on one relay cannot have the same name. The app then says: **You already have a room with that name on this relay. Choose another name.** The members see the new name at once if you are in the room. If you rename a room you are not in, the members see the new name the next time you are in that room.

### Delete a room

In the room's sheet, click **Delete room**. SquadVoice asks **Delete <room name>?** and says how many people lose access. The people who were let in once lose access too. **Delete** removes the room, and **Keep it** cancels. For the first half second the question takes no click, so a double click cannot delete a room. This cannot be undone. A room that the relay no longer has is removed from this PC with the same button.

The first room of a relay cannot be deleted. Lock it, or remove members inside it.

### Members and rules

Members, invites and rules of a room are managed inside that room. Enter the room, then use the host panel (**Remembered devices**, the lock) and **Settings → Hosting** for the room rules. When you are not in any room and have several rooms, **Settings → Hosting** says: **Each room has its own rules. Enter a room to change them here.**

### What the room states say

A room's sheet shows one of these sentences. The home screen shows a short form of it, and nothing when there is nothing to do. The dot of a relay is green when it is connected. Otherwise its state is below its name: **Connecting…**, **Does not answer**, **Needs an update**, or **Saved** when nothing is known yet.

| Sentence | What it means | What to do |
| --- | --- | --- |
| The relay has this room, but this PC does not. You can only delete it. | This PC does not have the room saved. | Delete it. |
| The relay no longer has this room. Delete it to remove it from this PC. | The relay does not know the room. | Delete it. |
| This room is not finished. Press Finish. | Making the room stopped before it was done. | Press **Finish**. |
| The room's files on this PC cannot be used. Enter it to see which file. | The files of the first room are damaged. | Enter it to see which file is wrong. |
| The room's files on this PC cannot be used. Delete it and make a new room. | The files of another room are damaged. | Delete it and make a new room. |
| The relay needs an update to manage rooms, or it no longer knows this PC as its owner. Update the relay. | The relay is too old for rooms, or this PC is no longer its owner. | Update the relay (see 12.10). |
| The relay does not answer. Check your connection and the server. | The relay cannot be reached now. | Check your connection and the relay. |
| A failed approval is not undone on the relay yet. Stay online and it is retried. | An approval that failed is still being taken back on the relay. | Stay online. SquadVoice retries. |
| Connecting… | The app is connecting to the room. | Wait. |
| You are in it | This is the room you are in. | Nothing. |
| *n* waiting to join | People are waiting in this room. | Answer their cards at the top of the home screen. |
| Ready | Nothing needs doing. The home screen shows no text then. | Enter the room. |

The room you entered last says **Last used** on the home screen when there is nothing more important to say.

### Rename or remove a relay

The **⋯** button of a relay's card opens its sheet: **Rename**, **New room here** and **Remove**. Removing works as in **Settings → Hosting**: the app forgets the relay, the server keeps its owner.

### Limits and what cannot be hidden

- A relay holds up to 8 rooms by default, the first room included. Its operator can set a number from 1 to 32 (see 12.6). Each room holds up to 16 people.
- All rooms of a relay have the same server address and port. Someone invited to two of your rooms can tell that both are on the same server.
- Someone invited to two of your rooms can also tell that one owner runs both, because the owner's key is the same in all rooms.
- Whoever runs the relay sees all of its rooms, as keys, but not what is said in them. See [14-rooms.md](14-rooms.md#what-isolation-cannot-hide).
