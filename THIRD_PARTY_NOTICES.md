# Third-Party Notices

Additional notices for adapted Orca code are in [apps/dashboard-v2/THIRD_PARTY_NOTICES.md](apps/dashboard-v2/THIRD_PARTY_NOTICES.md).

## libraries.dev (Jakub Antalik)

Amadeus dashboard-v2 uses the following packages from [libraries.dev](https://github.com/Jakubantalik/Libraries.dev):

- `thinking-orbs` 0.3.2 — live voice orb (rendered through its `engine` export)
- `border-beam` 1.4.1 — the look of the beam on the composer while a turn runs. The gradients, masks and timing of its dark mono style are copied into `apps/dashboard-v2/src/components/app/composer-beam.css`, which animates them with transforms; the package itself is not imported
- `voice-glow` 0.2.1 — level-driven glow on the composer during live voice

Copyright © 2026 Jakub Antalik.
Licensed under the [MIT License](https://github.com/Jakubantalik/Libraries.dev/blob/main/LICENSE).

The other packages are consumed from npm without source modifications.

### MIT license text

```text
MIT License

Copyright (c) 2026 Jakub Antalik

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```

## Go modules

### mvdan.cc/sh

The gateway uses the `syntax` package of [mvdan.cc/sh](https://github.com/mvdan/sh) (`mvdan.cc/sh/v3` v3.15.0) to parse shell commands for the approval gate (`internal/harness/shellparse`). Only parsing is used; nothing is interpreted or executed through it. The module is consumed without source modifications.

Copyright (c) 2016, Daniel Martí. All rights reserved.
Licensed under the BSD 3-Clause License (`BSD-3-Clause`):

```text
Copyright (c) 2016, Daniel Martí. All rights reserved.

Redistribution and use in source and binary forms, with or without
modification, are permitted provided that the following conditions are
met:

   * Redistributions of source code must retain the above copyright
notice, this list of conditions and the following disclaimer.
   * Redistributions in binary form must reproduce the above
copyright notice, this list of conditions and the following disclaimer
in the documentation and/or other materials provided with the
distribution.
   * Neither the name of the copyright holder nor the names of its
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

## Phone app icons

`apps/mobile/src/presentation/icon-glyphs.ts` holds icons of OpenAI's apps-sdk-ui (MIT License, Copyright 2025 OpenAI; full text in
[apps/dashboard-v2/THIRD_PARTY_NOTICES.md](apps/dashboard-v2/THIRD_PARTY_NOTICES.md)) and three drawings (CloudOff, LogOut, Lightbulb) from
[lucide](https://github.com/lucide-icons/lucide):

```text
ISC License

Copyright (c) Lucide Icons and Contributors

Permission to use, copy, modify, and/or distribute this software for any
purpose with or without fee is hereby granted, provided that the above
copyright notice and this permission notice appear in all copies.

THE SOFTWARE IS PROVIDED "AS IS" AND THE AUTHOR DISCLAIMS ALL WARRANTIES
WITH REGARD TO THIS SOFTWARE INCLUDING ALL IMPLIED WARRANTIES OF
MERCHANTABILITY AND FITNESS. IN NO EVENT SHALL THE AUTHOR BE LIABLE FOR
ANY SPECIAL, DIRECT, INDIRECT, OR CONSEQUENTIAL DAMAGES OR ANY DAMAGES
WHATSOEVER RESULTING FROM LOSS OF USE, DATA OR PROFITS, WHETHER IN AN
ACTION OF CONTRACT, NEGLIGENCE OR OTHER TORTIOUS ACTION, ARISING OUT OF
OR IN CONNECTION WITH THE USE OR PERFORMANCE OF THIS SOFTWARE.
```

## Phone link

The encrypted link between the phone and the computer uses these packages unmodified, under the MIT License (text above):

- `@noble/ciphers`, `@noble/curves`, `@noble/hashes` — Copyright (c) 2022 Paul Miller (https://paulmillr.com); `@noble/ciphers` also Copyright (c) 2016 Thomas Pornin
- `ws` — Copyright (c) 2011 Einar Otto Stangvik, Copyright (c) 2013 Arnout Kazemier and contributors, Copyright (c) 2016 Luigi Pinca and contributors
- `uqr` (the QR code) — Copyright (c) Project Nayuki, Copyright (c) 2023 Anthony Fu

`noise-vector.json` is a published test vector of the Noise Protocol Framework.
