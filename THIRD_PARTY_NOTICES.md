# Third-Party Notices

VMic itself is licensed under the **GNU General Public License v3.0** (see `LICENSE`).
The components below keep their own licenses, and this file reproduces their notices
where the license requires it.

---

## libopus

- Upstream: <https://opus-codec.org/> — <https://gitlab.xiph.org/xiph/opus>
- License: **BSD-3-Clause**
- Shipped as: `resources/darwin-arm64/libopus.dylib`, `resources/darwin-amd64/libopus.dylib`,
  `resources/windows-amd64/opus.dll`
- Use: Opus voice codec (encode/decode, in-band FEC, DTX, packet-loss concealment).

```text
Copyright 2001-2011 Xiph.Org, Skype Limited, Octasic,
                    Jean-Marc Valin, Timothy B. Terriberry,
                    CSIRO, Gregory Maxwell, Mark Borgerding,
                    Erik de Castro Lopo

Redistribution and use in source and binary forms, with or without
modification, are permitted provided that the following conditions
are met:

- Redistributions of source code must retain the above copyright
notice, this list of conditions and the following disclaimer.

- Redistributions in binary form must reproduce the above copyright
notice, this list of conditions and the following disclaimer in the
documentation and/or other materials provided with the distribution.

- Neither the name of Internet Society, IETF or IETF Trust, nor the
names of specific contributors, may be used to endorse or promote
products derived from this software without specific prior written
permission.

THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS
"AS IS" AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT
LIMITED TO, THE IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR
A PARTICULAR PURPOSE ARE DISCLAIMED. IN NO EVENT SHALL THE COPYRIGHT
OWNER OR CONTRIBUTORS BE LIABLE FOR ANY DIRECT, INDIRECT, INCIDENTAL,
SPECIAL, EXEMPLARY, OR CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT
LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES; LOSS OF USE,
DATA, OR PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND ON ANY
THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT
(INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE
OF THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
```

---

## librnnoise (RNNoise)

- Upstream: <https://gitlab.xiph.org/xiph/rnnoise>
- License: **BSD-3-Clause**
- Shipped as: `resources/darwin-arm64/librnnoise.dylib`, `resources/darwin-amd64/librnnoise.dylib`,
  `resources/windows-amd64/rnnoise.dll`
- Use: real-time noise suppression and its voice-activity probability output.

```text
Copyright (c) 2017, Mozilla
Copyright (c) 2007-2017, Jean-Marc Valin
Copyright (c) 2005-2017, Xiph.Org Foundation
Copyright (c) 2003-2004, Mark Borgerding

Redistribution and use in source and binary forms, with or without
modification, are permitted provided that the following conditions
are met:

- Redistributions of source code must retain the above copyright
notice, this list of conditions and the following disclaimer.

- Redistributions in binary form must reproduce the above copyright
notice, this list of conditions and the following disclaimer in the
documentation and/or other materials provided with the distribution.

- Neither the name of the Xiph.Org Foundation nor the names of its
contributors may be used to endorse or promote products derived from
this software without specific prior written permission.

THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS
"AS IS" AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT
LIMITED TO, THE IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR
A PARTICULAR PURPOSE ARE DISCLAIMED. IN NO EVENT SHALL THE COPYRIGHT
OWNER OR CONTRIBUTORS BE LIABLE FOR ANY DIRECT, INDIRECT, INCIDENTAL,
SPECIAL, EXEMPLARY, OR CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT
LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES; LOSS OF USE,
DATA, OR PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND ON ANY
THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT
(INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE
OF THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
```

---

## BlackHole 2ch (macOS)

- Upstream: <https://github.com/ExistentialAudio/BlackHole>
- Original author: **Existential Audio Inc.**
- License: **GPL-3.0**
- Shipped as: `resources/darwin-arm64/BlackHole2ch.driver`, `resources/darwin-amd64/BlackHole2ch.driver`
  (optional; fetched by `scripts/fetch-blackhole.sh` when not committed)
- Use: virtual audio loopback driver, installed into
  `/Library/Audio/Plug-Ins/HAL/` on the user's request.

BlackHole is an independent project. VMic bundles the unmodified official
driver and does not claim any trademark or endorsement of Existential Audio
Inc. Its source is available at the upstream repository above; as a GPL-3.0
component distributed with VMic, it carries the same license as VMic itself.

---

## VB-Audio Virtual Cable (Windows)

- Upstream: <https://vb-audio.com/Cable/>
- License: VB-Cable is **donationware and closed source**.
- **Not distributed with VMic.**

VMic never bundles a VB-Cable installer. When the driver is missing, the app
shows the third-party notice and either opens the official download page or
lets the user pick an installer they downloaded themselves, which the app runs
elevated (`runas`) with the user's consent. VB-Audio and VB-Cable are
trademarks of their respective owner; VMic is not affiliated with VB-Audio.

---

## Go modules

The full list of Go dependencies and their licenses is in `go.sum` and each
module's own repository; the runtime libraries above are the ones shipped as
native binaries inside the app bundle.
