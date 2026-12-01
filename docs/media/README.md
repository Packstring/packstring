# README media

These files are expected by the public README:

- `lanes.png` — the GPU lanes page showing two or more lanes with different models running.
- `performance.png` — the Performance page, showing live speed charts for a loaded model.
- `catalog.png` — the model catalogue showing models across local and remote hosts.

To retake them, start the demo in one terminal (`cd frontend; npm run demo`; it keeps running). Then, in a second terminal at the repository root, run `.\scripts\ui-screenshots.ps1 -Pages lanes,performance,catalog -Themes dark -Width 1600 -Height 1000`, then copy each `<page>-dark.png` here as `<page>.png`. The demo shows made-up data only.

For each screenshot:

- Use 1600×1000 or a similar wide desktop proportion.
- Save it as a PNG.
- Use the app's dark theme.
- Remove personal details before saving. Do not show user names in paths, LAN IP addresses, host names, or API keys.
- Example host labels may use generic names such as `gpu-box`.
