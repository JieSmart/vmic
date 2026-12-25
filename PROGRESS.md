# PROGRESS — VMic

Ledger of what is built, what was verified and how. Gate results are the
command output summaries from the run that closed each phase.

Toolchain at start: `go 1.27.4 darwin/arm64`, `mygo 1.0.0-beta.15`,
Xcode 27.3, `opus` via Homebrew, no `cmake`, no `rnoise`.

---

## Phase 1 — skeleton, settings, Liquid Glass UI

### Done

- [x] `go.mod` (`github.com/jiesmart/vmic`, `tool github.com/egoist/mygo/cmd/mygo`), `mygo.json`
- [x] `LICENSE` (GPL-3.0 full text), `THIRD_PARTY_NOTICES.md` (libopus, librnnoise,
      BlackHole 2ch, VB-Cable not-distributed notice)
- [x] Monorepo tree with module stubs: `cmd/vmic`, `internal/{app,config,i18n/locales,ui,audio/virtualmic}`
- [x] `internal/config`: `config.json` + `restore_input.json`, atomic writes, corrupt-file
      preservation, value repair, UUIDv4 instance ID, 6-digit PIN
- [x] `internal/i18n/locales`: `en-US` (source) + `zh-CN`, 113 messages, generated
      `catalog_gen.go` committed
- [x] `internal/ui`: model (signals only, no state in views), theme/qt styling,
      main window (sender / receiver / settings), tray card, takeover dialog,
      monitor headphone warning, offline code panel, level meter at 30fps,
      language + appearance switchers, `ui.Backend` seam so views test headless
- [x] `internal/app`: engine (start/shutdown, crash recovery, hotkey registration,
      tray + flyout, notifications), tray icon drawn in code
- [x] `internal/audio/virtualmic`: interface per Spec 03 §1, macOS CoreAudio via
      purego, Windows MMDevice/IPolicyConfig via COM vtable, other-platform stub,
      shared crash-recovery rule

### Exit gate (Phase 1) — PASS

```
$ go tool mygo vet                       → no output, exit 0
$ go tool mygo i18n check -generated     → • 113 messages in en-US, zh-CN, exit 0
$ go test ./internal/config/... ./internal/i18n/... ./internal/ui/...
                                         → ok config, ok ui (12 UI tests), exit 0
$ CGO_ENABLED=0 go build ./cmd/vmic      → OK
$ GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./cmd/vmic → OK
```

UI tests (headless, `ui.NewTester`, no microphone): role switch through the
tabs, mute relaying to the backend and flipping the tray label, takeover
countdown denying itself at zero and Allow sending the request ID, monitor
warning gate on first use plus cancel, language switch keeping the page,
three-step appearance cycle, connect sending the form and reporting refusal,
connect with no address explaining instead of calling, driver card offering
install, RNNoise greying out with its reason, level-change render budget
(`Made` unchanged), tray card summary + open, tray disconnect, offline answer.

### Deviations and decisions recorded

1. **MyGo version.** `go.mod` pins `v1.0.0-beta.15`, the newest release and the
   version the installed CLI is. The specs' code samples (`ui.Column(c)`,
   `.Padding()` chains, `if btn.Clicked()`) are pre-1.0 shapes; the pinned
   MyGo uses call-less constructors, signals and bindings. GOAL §2 makes the
   actual schema the tiebreaker, so the code follows the pinned API and keeps
   the specs' behaviour (Signal-only state, `c.Post` for cross-thread,
   `WhenReady` ordering).
2. **Segmented control drives the role.** Choosing the Sender or Receiver tab is
   what makes that role active, so the tab is both the navigation and the
   role switch the spec asks for; a running session of the other role is
   stopped first.
3. **Mute button lives where the spec puts it:** the tray card and the sender
   page. The receiver page has no microphone of its own to mute.
4. **Level meter** is fed by a 33ms ticker reading atomics, per Spec 05 §1, not by
   the audio callback writing signals.
5. **`mygo.json` uses the real field names** (`main`, `out`, `i18n.dir`,
   `macos.infoPlist`). The spec's `entry`/`template`/`resources`/`linux.webview`
   keys do not exist in this CLI; `resources/` is discovered by convention and
   `resources/<goos>-<goarch>/` is merged by the builder.

---

## Phase 2 — zero-cgo audio engine, C thin library, virtual sound card loop

### Done

- [x] `native/vmic_audio/`: `opus_wrapper.c` (8 fixed-arity Opus controls),
      `coreaudio_out_darwin.c` (HAL render callback + lock-free SPSC ring, no
      allocation/lock/logging/callback on the real-time thread), `vmic_audio.h`,
      `CMakeLists.txt` (hidden visibility, `@loader_path` install name, Windows
      static CRT)
- [x] `scripts/stage-libs.sh` (cmake or clang, stages dylibs, rewrites install
      names, **re-signs ad hoc**), `scripts/check-libs.sh` (otool dependency and
      build-path gate, Windows import gate)
- [x] `scripts/fetch-rnnoise.sh`, `scripts/fetch-blackhole.sh` (fetch, never
      commit, the BSD-3 / GPL-3 third-party binaries)
- [x] `internal/audio`: `format.go` (48k/1ch/480/960, dBFS, peak, RMS),
      `framer.go` (allocation-free 480-sample FIFO, `ProcessInto` drop counting,
      `Interleave`/`DeinterleaveToMono`)
- [x] `internal/audio/dsp`: gain + rational soft limiter, 5ms click-free mute
      (sample-counter ramp), RNNoise via purego (±32768 scaling, VAD
      probability, graceful absence), Opus encode/decode/FEC/PLC via purego +
      the wrapper, per-platform library loading (`Dlopen` on Unix,
      `LoadLibrary` on Windows)
- [x] `internal/audio/jitter`: 16-bit sequence unwrapping, reordering, DTX
      detection by marker bit, gap size and timestamp jump, FEC recovery keeping
      the later packet buffered, PLC only for real holes, latched priming,
      hysteresis drift trim in samples, full statistics
- [x] `internal/audio/playback`: Output Format Adapter (mono→2ch equal
      amplitude, planar and surround), drift `Trim`, non-blocking `ThePlayer`,
      independent `Monitor` (own ring, own volume, own failure path), macOS sink
      over `libvmic_audio`, Windows WASAPI sink (hand-bound COM, `GetMixFormat`
      honoured), other-platform sink that reports rather than pretends
- [x] `internal/audio/virtualmic` crash recovery wired into the engine

### Exit gate (Phase 2) — PASS

```
$ ./scripts/check-libs.sh
  otool -L libopus.dylib, libvmic_audio.dylib → only @loader_path, /usr/lib,
  /System/Library; no /opt/homebrew or build path
  check-libs: OK
$ go test -race ./internal/audio/...
  ok audio, ok audio/dsp, ok audio/jitter, ok audio/playback, ok audio/virtualmic
$ GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./internal/audio/...
$ go tool mygo i18n check -generated → 113 messages
$ CGO_ENABLED=0 go build ./...
```

Audio tests, all hardware-free: framer across 1/2/3/127/256/337/480/481/512/
960/1000/1024/4800-sample blocks with per-sample equality and `AllocsPerRun == 0`;
gain/limiter finite and in range at 0–200%, transparent below the knee, bending
above it symmetrically; mute ramping monotonically to exactly zero over 240
samples and back; VAD hangover of 20 frames, energy fallback; **Opus round trip
against the real libopus** (compression ratio, no NaN, 960 samples out), FEC
recovery and PLC, wrong-frame-size rejection; jitter reordering, 16-bit wrap,
single-loss FEC, DTX by marker, DTX by timestamp jump, 5% loss + delaying stream
delivering every arrived packet, both drift directions, late/duplicate counting;
adapter 2ch/1ch/4ch and planar equality; monitor volume, overflow drop with the
main path proven unaffected, device-failure shutdown reported once.

### Deviations and decisions recorded

1. **`install_name_tool` invalidates the ad-hoc signature**, and macOS then
   kills the process that `dlopen`s the library — observed here as `signal:
   killed`, not an error. `stage-libs.sh` re-signs every staged dylib, which is
   the fix and a required step for anyone rebuilding by hand.
2. **Opus variadic controls go through the C wrapper**, as Spec 01 §4.1 says;
   when the wrapper is absent the codec still runs on its defaults rather than
   failing, and `Available` reports the degradation.
3. **purego has no `Dlopen` on Windows.** Library loading is per platform
   (`openLibrary` in `loader_unix.go` / `loader_windows.go`); `RegisterLibFunc`
   takes the `LoadLibrary` handle directly.
4. **The limiter is a rational knee, not tanh.** With only 0.05 of headroom a
   tanh saturates within ~1 dB, which is hard clipping with extra steps; `u/(u+1)`
   spreads a 2× overdrive across the remaining headroom and stays monotonic.
   Tested at 1.0/1.5/2.0.
5. **The mute ramp counts samples, not floats.** Accumulating a float step left
   attenuation at 2.3e-15 instead of 0, which is the drift a naive ramp has;
   counting lands on exactly zero.
6. **The jitter buffer latches `primed`.** Requiring the target depth on every
   pull would swallow the tail of every stream; once primed it serves every slot
   and outputs silence when starved.
7. **`librnnoise` is not in Homebrew**; `fetch-rnnoise.sh` builds it from source,
   so RNNoise tests skip with a reason on a checkout that has not run it. Opus
   tests run against the real library because Homebrew ships it.
8. **`librnnoise` remains optional at run time** per Spec 02 §2.4: the UI greys
   the switch and shows the reason instead of failing to start.

## Phase 3 — WebRTC, LAN discovery, `vmic-relay`

### Done

- [x] `internal/transport/signaling`: the wire protocol (envelope, all 13
      message types, error codes), `PINHMAC`/`VerifyPIN` bound to the DTLS
      fingerprint, `ChallengeRecord` TTL + single-use, the **authority** (single
      arbiter, epoch, takeover with 15s deadline, 60s revoked set, rate limit,
      receiver/sender reconnect rules) shared by relay and LAN, offline code
      codec (JSON→gzip→base64url, whitespace tolerant, decompression bounded),
      WebSocket client with handshake and pinned-TLS config for LAN `wss://`
- [x] `internal/relay`: room table, hello/challenge/join over real WebSockets,
      per-IP connection limit, room lockout after 5 wrong PINs, `room_not_found`
      for an uncreated room, takeover request/decision/kick, pending lifetime,
      idle room reaping, TURN REST credentials (1h, `username=<ts>:<room>`),
      bundled `pion/turn` with static public-IP relay generation, TLS serving
- [x] `cmd/vmic-relay` with the spec's flags, `deploy/vmic-relay/{Dockerfile,
      docker-compose.yml,.env.example}`
- [x] `internal/transport/webrtc`: Opus-only media engine, send track with
      monotonic sequence/timestamp (960 per packet), negotiated DataChannel,
      trickle and non-trickle modes with `GatheringCompletePromise`, DTLS
      fingerprint extraction, RTT/loss/bitrate/jitter stats
- [x] `internal/transport/discovery`: `_vmic._tcp` advertise and browse over
      pion mDNS v2, explicit multicast group join on usable interfaces,
      virtual-interface and virtual-network filtering (Docker/podman/Docker
      Desktop, VPN/tunnel by name), TTL expiry, stable ordering

### Exit gate (Phase 3) — PASS

```
$ go test -race ./internal/relay/... ./internal/transport/...
  ok relay, ok discovery, ok signaling, ok webrtc
$ CGO_ENABLED=0 go build ./cmd/vmic-relay
$ GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./cmd/vmic-relay
$ GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./cmd/vmic-relay
```

**The WebRTC integration test is a real loopback**, not a mock: two `pion`
peers in one process complete ICE, DTLS and SRTP, an Opus packet written on one
side is read on the other byte-for-byte with consecutive sequence numbers, the
DataChannel delivers a control message, and `ReadStats` reports non-zero RTT or
bitrate — the four things Spec 06 §1 asks of that row.

Relay tests drive real WebSockets end to end: right PIN joins, wrong PIN is
`auth_failed`, expired nonce is `challenge_expired`, an unknown room is
`room_not_found`, five wrong PINs lock the room and then a *correct* PIN still
gets `rate_limited`, SDP and ICE forward unchanged with their epoch, A+B+C
gives `takeover_busy` to C while B's request is pending, approval tells B
`joined` and A `kicked`, A's immediate re-hello is `kicked` again, a 15s
timeout leaves A in place, the TURN credential's username carries the room and
expires in exactly one hour, and garbage on the socket is reported without
dropping the connection.

### Deviations and decisions recorded

1. **The authority is shared, not duplicated.** The relay's room and the LAN
   receiver both call `signaling.Authority`; duplicating the takeover rules is
   how the two paths would drift apart.
2. **The relay holds a room's PIN in memory.** Verifying an HMAC whose key is
   the PIN requires it. That is the trust model of a self-hosted relay, and the
   media never depends on the relay's honesty (DTLS-SRTP is end to end). A
   room exists only once a receiver creates it, so a sender cannot mint one.
3. **The DTLS fingerprint is inside the PIN HMAC** as the spec's formula says,
   which is what makes an SDP swap detectable. Tested both ways.
4. **Nonces are single-use** in addition to expiring: a captured exchange
   cannot be replayed on a fresh connection.
5. **`172.16.0.0/12` is not blocked wholesale.** It is a common real LAN range;
   the blocklist names Docker's, podman's and Docker Desktop's defaults instead,
   and the interface-name filter covers the rest.
6. **Without trickle ICE the peer waits for gathering** before exporting an SDP.
   Without that wait an offline code would carry no candidates at all — the
   first version of the test connected two peers whose offer had zero
   `a=candidate` lines.
7. **The relay needs `--secret` and `--public-ip`** and refuses to start without
   them: an unsigned TURN server is an open relay.
8. **`pion/mdns/v2` has no `Listen` helper**; the socket, the group join and
   `NewServer` are wired by hand so the interface selection is explicit.

## Phase 4 — session machine, takeover, reconnect, release

### Done

- [x] `internal/session`: `State` (Idle / Connecting / Connected / Reconnecting /
      PendingTakeover), `Backoff` (1→2→4→8→15s, ±20% jitter, reset on success),
      `ShouldReconnect` / `ReasonFromCode` (kicks, refusals, auth failures and a
      user's disconnect never retry), `Controller` with a `MediaPeer`/`Transport`
      seam, the jitter+decode+play receive path, the monitor fed from the same
      frame through its own buffer, takeover prompt/answer, stats ticker
- [x] Full wiring in `internal/app`: transmit chain (framer → gain → mute →
      RNNoise → VAD → 2×10ms → Opus → transport), capture through MyGo's
      `plugins/audiocapture`, receive chain (jitter → Opus → adapter → virtual
      sound card), the LAN receiver hosting the relay as its own authority,
      `wss://` with a pinned per-launch certificate, relay and offline transports,
      launch-at-login, crash recovery and default-microphone takeover/restore
- [x] Takeover notification (system notification + in-app dialog), idle-room
      reaping, per-IP limits, room lockout

### Exit gate (Phase 4) — PASS

```
$ go tool mygo vet                      → no output, exit 0
$ go tool mygo i18n check -generated    → • 113 messages in en-US, zh-CN
$ go test -race ./...                   → 13 packages ok, 168 tests, 0 skipped
$ CGO_ENABLED=0 go build ./cmd/vmic                          → OK
$ GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./cmd/vmic → OK
$ CGO_ENABLED=0 go build ./cmd/vmic-relay                    → OK
$ GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./cmd/vmic-relay → OK
$ GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./cmd/vmic-relay → OK
$ ./scripts/check-libs.sh               → check-libs: OK
$ docker build -f deploy/vmic-relay/Dockerfile -t vmic-relay . → 16.6 MB image
$ docker compose up -d (deploy/vmic-relay)  → container "healthy"
$ hello → challenge → join in the container → receiver epoch 1, sender epoch 2
$ go tool mygo build -platform darwin/arm64      → VMic.app 18.6 MB, dmg 5.6 MB
$ go tool mygo build -platform darwin/universal  → VMic.app 46.3 MB, dmg 18.6 MB
$ go tool mygo build -platform darwin/universal,windows/amd64
                                                 → .app/.dmg, VMic.exe 20.1 MB
```

**Packaging is verified, not assumed.** `mygo build` signs the bundle inside-out
(libraries first) and `codesign --verify --deep --strict` passes on the result.
The universal bundle carries all three native libraries as `arm64 x86_64` fat
binaries plus the BlackHole driver, and the Windows binary compiles (its NSIS
installer is the only missing piece, and `makensis` is an optional tool).

**The app runs on the host.** Launched from the bundle, the arm64 and the
universal build alike:

- the window opens at 520x640 DIPs with the Liquid Glass segmented control and
  cards drawn;
- the receiver page shows the virtual microphone as not installed, in its
  warning colour, with the three install actions;
- the menu bar carries `VMic / 发射 / 接收`, built from the catalogs, so the
  saved `zh-CN` is the language the window shows;
- the tray icon is created without error, and a silent-to-tray start leaves zero
  windows with the process alive;
- the saved settings round-trip (`client_instance_id`, role, theme, hotkey).

Running it found four defects the tests could not, all fixed: a misnamed
CoreAudio symbol (`GetPropertySize` for `GetPropertyDataSize`) that panicked on
launch, a `purego` binding that turned a wrong name into a crash instead of a
reported failure, a launch-at-login call that logged an error on every start on
an ad-hoc-signed build, and a `SetLocale` before `Run` that the macOS default
resolution discarded, leaving the window in English while the settings file said
`zh-CN`. A fifth was found by reading the result rather than the log: the
takeover dialog is drawn inside the main window, so a takeover that arrived
while the app was in the menu bar was invisible. The window is now raised
before the prompt shows (`Model.OnRaiseWindow`), and the notification goes out
alongside it.


**The end-to-end test is the one that matters most**
(`internal/session/e2e_test.go`): a real `relay.Server` on a real port, two real
pion peers, a real Opus encoder and decoder, and both session controllers. A tone
encoded on the sender arrives decoded at the receiver's sink — **50 of 50 frames,
49 delivered, 0 concealed, 0 mistaken for DTX silence** — repeatably under
`-race`. Everything else but the microphone and the sound card is the production
code path.

### Deviations and decisions recorded (Phase 4)

1. **A receiver's `Connect` does not block waiting for an offer.** The first
   version did, and the end-to-end test caught it as a 15-second hang: a
   receiver joins a room the sender has not offered into yet. The receiver now
   answers the offer whenever it arrives; only a sender waits synchronously,
   because only a sender initiated.
2. **The relay does not compare epochs on forwarded SDP.** The two ends are at
   different epochs by construction (receiver at N, sender at N+1), so a check
   dropped every message the earlier joiner sent. This was found by the
   end-to-end test as an answer that never arrived. The epoch orders the
   authority's arbitration, which happens *inside* the authority; media
   correctness comes from the DTLS fingerprint bound into the PIN HMAC.
3. **`epochOf` reads the raw JSON map, not a typed struct.** A struct's zero
   value cannot tell `"epoch": 0` from the field being absent, and the first
   session's epoch 1 would have looked like no epoch.
4. **`InstallDriver`'s interface is per platform.** The sink's device argument
   is a string on both platforms — a CoreAudio object ID as decimal on macOS, the
   endpoint ID on Windows — because the first version gave the two platforms
   different types and the app could not call either without a build tag at the
   call site.
5. **The monitor is created before the session and handed to it**, not created
   later: a monitor made after the session would miss the first audio. The
   controller has `SetMonitor` for the switch's later changes.
6. **The offline path creates a real session** on the peer the code was
   negotiated on. The first version returned a bare transport that nothing
   drove, so an offline connection would have had no audio and no statistics.
7. **`ui.Backend` is asserted at compile time** (`var _ ui.Backend = (*Engine)(nil)`),
   which is what would have caught the monitor and offline gaps above the moment
   they appeared.

---

## Pending Manual Verification

Everything below needs a second machine, a driver installed into the system, a
signing identity or a real network. None can be proven on this one Mac.

### Verified on this host (not pending)

- `go tool mygo build -platform darwin/arm64`, `darwin/universal` and
  `darwin/universal,windows/amd64` all package and sign.
- The app launches from all three bundles, renders the window, the Glass
  material, the catalog-built menu bar and the tray icon, and starts silent to
  the tray.
- `librnnoise` is built and staged for both architectures; the RNNoise tests
  **run** rather than skip (a frame scores 0.95 speech probability, speech and
  silence are told apart, the 10ms frame contract is enforced).
- `libopus` is built and staged for both architectures; the Opus round-trip and
  FEC/PLC tests run against it.
- The BlackHole 2ch driver is fetched from the signed official pkg, its bundle
  signature verifies, and it is staged for both architectures and bundled into
  the app.
- **The three Windows DLLs are built with mingw-w64** and import only KERNEL32
  and the UCRT (no MSVC runtime, no libgcc, no libwinpthread):
  `opus.dll` 605 KB with 425 named exports, `rnnoise.dll` 5.7 MB with 45,
  `vmic_opus_wrap.dll` 546 KB exporting all 8 `vmic_opus_*` shims. Every symbol
  the Go side registers was checked against the DLL meant to carry it, and
  `mygo build -platform darwin/universal,windows/amd64` reports
  "Copied 3 resources next to the executable" with the three files beside
  `VMic.exe`. `check-libs.sh` now asserts those exports, which is the check that
  would have caught the libraries being absent. The whole set is reproducible
  with one command, `scripts/stage-windows-libs.sh`.
- **The relay image builds and runs, and a real handshake succeeds inside it.**
  `docker build -f deploy/vmic-relay/Dockerfile -t vmic-relay .` produces a
  16.6 MB image (distroless static, non-root). Started as a container and also
  through `docker compose up -d` (which reports it `healthy`), a client process
  completed `hello → challenge → join` against it: the receiver joined at epoch
  1, the sender at epoch 2 (the authority's monotonic advance), `joined` carried
  `stun:` plus a `turn:` entry whose username was `<unix_ts+3600>:<room>` (the
  1h TURN REST credential of Spec 04 §4.2), and a wrong PIN was refused with
  `auth_failed`. `--no-turn` mode was exercised the same way. `/healthz`
  answers 200 while `/` answers 404, which is what the path fix below rests on.
  `cmd/vmic-relay` the standalone binary was run directly too (`--help` inside
  the container, and the same handshake against the container's port mapping).

Running the container found three defects no unit test could, all fixed:

1. **The relay URL had no `/signal` path.** The relay serves signaling at
   `/signal` (as the LAN receiver's `RewriteToWSS` already built), but
   `app.wsURL` returned the bare host. The end-to-end test spelled `/signal` out
   itself, so every test passed while a relay address typed without a path got a
   404. `wsURL` now appends `/signal` unless the operator named a path.
2. **The DTLS fingerprint bound into the PIN HMAC was empty.** `LocalFingerprint`
   read it out of the local SDP, and the join happens *before* the offer exists,
   so the HMAC covered `""` while looking valid — the anti-MITM property of
   Spec 04 §1 was not actually in force. The peer now mints its DTLS certificate
   up front (ECDSA P-256, handed to pion via `Configuration.Certificates`) and
   answers the fingerprint from it. A test asserts it is non-empty before the
   offer and identical to the one in the offer afterwards.
3. **The relay's TURN credential was received and dropped.** `joined.ice_servers`
   was never applied to the peer, so a symmetric NAT had only STUN and the TURN
   fallback the spec promises could not happen. The peer gained
   `SetICEServers`, applied between the join and the offer — the window pion
   documents for `SetConfiguration`. A relay with no `--public-ip` also used to
   publish the malformed `stun::3478`; it now publishes nothing, and the client
   filters any such URL rather than passing the whole configuration to pion.

### macOS receive loop
1. Install BlackHole from inside the app: the admin prompt, `coreaudiod`
   restart, and the device appearing within 5s.
2. Connect a sender, confirm the system default input switches to BlackHole, and
   that Zoom / Chrome / QuickTime record the remote voice while local playback
   is unaffected.
3. Disconnect, then `kill -9` the app mid-session: the default microphone must
   return on both paths.
4. Sample-rate alignment: set BlackHole to 44.1kHz first, confirm the app sets it
   back to 48kHz.

### Windows (runtime behaviour, with the DLLs now built)
The three DLLs are built and in the package (see "Verified on this host"); what
remains is running them on Windows.

5. Sender: `VMic.exe` runs, captures from WASAPI, and reaches a Mac receiver with
   end-to-end latency under ~60ms. Its Opus and RNNoise now load from
   `opus.dll` / `rnnoise.dll` beside the executable.
6. Receiver: the VB-Cable download page and the "choose installer" path both
   work; `IPolicyConfig` switches all three roles; Teams sees `CABLE Output`.
7. `ErrAutoSwitchUnsupported`: the banner and its "open sound settings" button
   appear when the switch is refused.

### Network
8. Public relay, the parts that need two networks: two machines on different
   networks, room + PIN, P2P first then the bundled TURN actually carrying media.
   (The image, its handshake and its TURN credential are verified on this host;
   see "Verified on this host". What is untested is a real NAT traversal and
   TURN relay allocation across the internet, which needs a public address.)
9. LAN auto-discovery: mDNS finds the receiver, the pinned certificate is used,
   and a manually typed IP also connects.
10. Offline codes: sender → receiver → answer, pasted both ways, audio flows.
11. Takeover: sender A online, sender B connects, the receiver's dialog and
    notification appear, Allow hands over, A stops retrying.

### Monitor (M7)
12. Headphones: the first-enable warning, then audible independent-volume
    monitoring; unplugging the headphones stops the monitor and leaves the
    virtual microphone's stream running.

### Signing and packaging (the parts that need an identity)
13. A Developer ID signature and notarization: the build signs ad hoc, which is
    enough to run locally and not enough for another Mac's Gatekeeper.
    Notarization needs `xcrun notarytool` credentials.
14. The Windows installer: `VMic.exe` is built; the NSIS package needs
    `makensis`, which is not installed here (`mygo build` says so and skips it,
    which is why the run reports only the binary).

### RNNoise (audible confirmation)
15. The library is built, staged and tested programmatically. What remains is
    listening: turn the switch on in a call and confirm the fan and room noise
    drop without the voice sounding thin.

### Known limitations, by design
- The `linux` targets build the client (`CGO_ENABLED=0 go build`) but the Linux
  build has no virtual sound card there; the app says so rather than pretending.
- `rnnoise` is built from a source tag whose `vec_neon.h`/`vec.h` include an
  `os_support.h` the tag never generates, and whose x86 build references a
  `celt_lpc_sse.h` it does not ship. `scripts/fetch-rnnoise.sh` writes the first
  as a shim; the x86 build defines the two SSE macros away (`-U`) and uses the
  generic path, which is slower but correct. Both are upstream gaps of that tag,
  recorded in the script.
- The rnnoise DLL is 5.7 MB because the model data is compiled in, which is how
  upstream ships it.

### Reproducing the Windows libraries
`brew install mingw-w64` (the script also finds it under
`/opt/homebrew/opt/mingw-w64/bin`), a local opus source tree, and rnnoise from
`scripts/fetch-rnnoise.sh`; then one command builds and stages all three:

```sh
scripts/stage-windows-libs.sh <opus-source-dir>   # or OPUS_SRC=<dir>
scripts/check-libs.sh
```

It configures opus for `x86_64-w64-mingw32` once into `build/windows-libs/`
(kept afterwards, so a rerun skips the configure), then links each DLL. The
reason each build looks the way it does:

- opus is wrapped from the static archive with `-Wl,--whole-archive`: `-shared`
  over a static archive exports nothing, which is how an earlier attempt
  produced a 4 KB DLL with no symbols.
- rnnoise is compiled with `-UOPUS_X86_MAY_HAVE_SSE4_1 -UOPUS_X86_MAY_HAVE_SSE2`
  because the tag's x86 path wants a `celt_lpc_sse.h` it never ships; the
  generic path is slower and correct.
- every link passes `-static-libgcc -static -Wl,--kill-at`, since the DLLs must
  not depend on a runtime a clean Windows lacks.

The mingw toolchain stays out of `stage-libs.sh` on purpose: it is optional, and
a developer without it must still be able to stage the macOS libraries.

### Building and running the relay image

The Dockerfile takes the repository root as its build context (it compiles the
Go module), which is what the compose file passes (`context: ../..`). Building
from the deploy directory alone fails at `COPY go.sum`, since the module files are
not there:

```sh
# Correct: repo root as the context.
docker build -f deploy/vmic-relay/Dockerfile -t vmic-relay .
# Or through compose, which sets the context for you.
cd deploy/vmic-relay && cp .env.example .env   # set RELAY_SECRET and PUBLIC_IP
docker compose up -d

# A handshake against a running relay: the receiver first, then the sender.
#   ws://127.0.0.1:8443/signal  (the /signal path is required)
```

`.dockerignore` keeps `build/`, `resources/`, `native/rnnoise/` and `.git/` out
of the context. Without it the 149 MB `build/` directory was sent to the daemon
on every build, which took the transfer from 8.6 kB to 282 MB.
