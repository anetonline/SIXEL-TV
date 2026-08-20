<img width="1104" height="858" alt="image" src="https://github.com/user-attachments/assets/1aa88494-8aaa-4890-bf49-31f8e711a7d0" />

 ANet SIXEL-TV v2.0 — YouTube BBS Door
--------------------------------------------------------------

A BBS door that streams YouTube video to SyncTERM users as
sixel graphics inside an ANSI CRT-TV frame, with out-of-band
MP3 audio the user can open on their phone.

This distribution contains six archives.  Pick the one that
matches where you'll run the door.

--------------------------------------------------------------
ALL versions can be downloaded here:
--------------------------------------------------------------
https://a-net-online.lol/sixel-tv/index.html

--------------------------------------------------------------
 WHICH ARCHIVE DO I WANT?
--------------------------------------------------------------

  My BBS runs on ...                      Use this archive:
  --------------------------------------- --------------------
  Linux (any modern 64-bit distro)        sixeldr-linux.zip
  Windows 10 or 11 (64-bit)               sixeldr-win64.zip
  Windows 10 or 11 (32-bit)               sixeldr-win32.zip
  Windows 7 or 8 (64-bit)                 sixeldr-w7x64.zip
  Windows 7 or 8 (32-bit)                 sixeldr-w7x86.zip
  I want to modify / rebuild it           sixeldr-src.zip

If you're on modern Windows you can use EITHER the "win" or
the "w7" build — the w7 ones just target a slightly older Go
toolchain (1.20 vs 1.22) so they also run on Windows 7.

Synchronet's own bitness does NOT have to match the door's.
A 32-bit Synchronet can spawn a 64-bit door just fine.

--------------------------------------------------------------
 CLIENT REQUIREMENTS
--------------------------------------------------------------

Your users need a sixel-capable terminal to actually SEE the
video.  Known-working clients:

  * SyncTERM            (the usual BBS client)
  * foot                (Linux Wayland)
  * WezTerm             (cross-platform)
  * xterm -ti 340       (Linux/Unix)
  * mlterm              (Linux/Unix)
  * Contour             (cross-platform)
  * Windows Terminal    (recent versions)

These clients draw the ANSI UI but cannot decode sixel; the
door detects that at startup and shows a "your terminal
doesn't support sixel" screen before disconnecting:

  * NetRunner
  * MagiTerm
  * IGTerm
  * PuTTY (classic)

--------------------------------------------------------------
 SERVER REQUIREMENTS
--------------------------------------------------------------

On whatever host runs the door, you need:

  * yt-dlp  (KEEP IT CURRENT — YouTube breaks stale versions)
  * ffmpeg  (must include libmp3lame for the audio server)

Each platform's README has the specifics on how to install
those.  The Linux archive even ships an install-bbs-deps.sh
script that does it all automatically.

--------------------------------------------------------------
 WHAT THE USER EXPERIENCE LOOKS LIKE
--------------------------------------------------------------

1.  User picks "YouTube (Sixel)" from the BBS menu.
2.  Door draws a retro ANSI CRT-TV on their screen and prompts
    for a search term or URL.
3.  User types "aquarium 4k" and presses Enter.
4.  Door runs yt-dlp search, shows 10 channels inside the TV
    screen area as a menu.
5.  User presses 1-9 (or 0 for channel 10).
6.  Video starts rendering as sixel inside the TV frame.  A
    short HTTP URL appears below the TV:
         AUDIO -> http://YOUR-BBS:18080/a/a7f3b2c9
7.  User opens that URL on their phone or browser.  Audio starts
    streaming.
8.  User presses ENTER or Q to stop, picks the next video.

--------------------------------------------------------------
 GETTING HELP
--------------------------------------------------------------

Each archive's README has platform-specific install steps
and troubleshooting notes.  Start there.  Logs go to:

    /tmp/sixeldoor.log         on Linux
    %TEMP%\sixeldoor.log       on Windows

--------------------------------------------------------------
By StingRay of A-Net Online BBS - https://a-net.online
telnet://bbs.a-net.online:1337 ssh://bbs.a-net.online:1338
--------------------------------------------------------------

--------------------------------------------------------------
 LICENSE
--------------------------------------------------------------

MIT.  Use, modify, redistribute — just don't blame anyone if
your BBS catches fire.
