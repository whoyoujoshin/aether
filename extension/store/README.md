# Store images

The Chrome Web Store listing's images ([STORE-LISTING.md](../STORE-LISTING.md)):
four 1280×800 screenshots, the 440×280 small promo tile and the 128×128
icon. The screenshots are the real popup and approval pages from
`extension/dist`, with example wallet state on aether-1 (made-up
addresses, no keys) given through a stub of the `chrome.*` API.

To make them again after the UI changes:

    (cd extension && node build.mjs)
    node extension/store/shoot.mjs extension/dist <tmp dir>
    python3 extension/store/compose.py <tmp dir> extension/store extension/static/icon.png

`shoot.mjs` needs Playwright's Chromium; `compose.py` needs Pillow and the
Inter fonts in `/usr/share/fonts/opentype/inter/`.
