# KeePassGO Browser Extension

Shared extension assets for Firefox and Chromium-based browsers live here.

- `manifest.firefox.json` uses the fixed Firefox extension id `browser@keepassgo.invalid`
- `manifest.chromium.json` is the Chromium/Chrome manifest template
- `background.js` talks to the native messaging host `org.keepassgo.browser`
- `content.js` fills username and password fields on the current page
- `options.html` stores the local gRPC address and API token in browser extension storage

The extension sends the API token to the native host on each request. The bridge does not store the token on disk.
