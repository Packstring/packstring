# Desktop UI: tokens, components and navigation

The Packstring window is Svelte 5 in [`frontend/src`](../../frontend/src). This
page is the house style. New UI should use it; older pages move over one at a
time.

## Navigation

A sidebar on the left groups the pages by task:

| Group | Pages |
|---|---|
| Run | GPU lanes (home), llama-swap |
| Models | Library, Explore, Catalog |
| Monitor | Performance, History, Logs |
| Configure | Config, Settings |
| Hosts | This PC and each paired host (shown once a host is paired) |

Text size controls sit at the bottom. Below 900px wide the sidebar becomes
an icon rail, with each page's name as its tooltip. Choosing a page always
shows this PC; choosing a paired host shows its read-only view. `#lanes`,
`#models`, `#performance` and the other page names in the URL open that page
at start; `#settings` opens Settings; `#host:<id>` opens a paired host (`#host:workstation` in demo mode).

## Look

- Compact: 13px body text, a 4px spacing scale, small controls. Packstring
  shows a lot of live numbers, so density beats white space.
- Colours come from the app icon: a blue accent (`#2f6fde` light,
  `#5b93f5` dark) on neutral greys, with the gold string colour kept for the
  brand mark only.
- Light and dark themes follow Windows (`prefers-color-scheme`). Every colour
  is a token, so a page that uses tokens gets both themes for free.

## Tokens

All tokens are CSS custom properties in [`app.css`](../../frontend/src/app.css).

| Group | Tokens | Use |
|---|---|---|
| Surfaces | `--bg`, `--surface`, `--surface-2`, `--sidebar` | Window, cards, hover rows and insets, navigation |
| Text | `--text`, `--muted`, `--subtle` | Main text, secondary text, hints and placeholders |
| Lines | `--border`, `--border-strong` | Card and table lines, control outlines |
| Brand | `--accent`, `--accent-hover`, `--accent-soft`, `--on-accent` | Primary buttons, selection, links |
| Status | `--ok`, `--warn`, `--err` and their `-soft` backgrounds | Badges, messages |
| Vendors | `--amd`, `--nvidia`, `--intel` | GPU vendor tags only |
| Spacing | `--sp-1` to `--sp-6` (4, 8, 12, 16, 24, 32px) | Gaps and padding |
| Type | `--fs-xs` 11, `--fs-sm` 12, `--fs-md` 13, `--fs-lg` 15, `--fs-xl` 18px | Captions, help, body, card titles, page titles |
| Radius | `--r-sm` 4, `--r-md` 6, `--r-lg` 10px, `--r-pill` | Chips, controls, cards, badges |
| Effects | `--shadow-sm`, `--shadow-lg`, `--focus` | Cards, dialogs, keyboard focus |

`--panel` is the old name for `--surface` and stays until no page uses it.

## Shared components

These are global classes in `app.css`, wrapped in `:where()` so they add no
specificity. A page's scoped styles still win, which lets each page drop its
local copies when it moves over.

- **Buttons:** a plain `<button>` is the default style. Add `primary` for the
  one main action in a view, `danger` for destructive actions, `ghost` for
  quiet toolbar buttons, `link` for inline text actions, and `sm` for buttons
  inside tables and dense rows.
- **Fields:** `input`, `select` and `textarea` share one outline, padding and
  focus ring.
- **Card:** `.card` (or the older `.panel`) is the one container. Put a title
  and optional help line in `.card-head`.
- **Page header:** `.page-head` holds the page title (`h1`), one line of help
  (`p`) and an `.actions` group on the right.
- **Badge:** `.badge` with `ok`, `warn`, `err` or `accent` for status labels
  such as "ready" or "starting".
- **Table:** `table.table` for data tables (History, Catalog, Logs).
- **Helpers:** `.muted`, `.subtle`, `.small`, `.err`, `.warn`, `.ok`, `.row`,
  `.between`, `.stack`, `.sr-only`.

## Conventions

- Use tokens, not raw colours, pixel font sizes or radii.
- One primary button per view. Destructive actions are never primary.
- UI text is plain English, sentence case, no jargon where a plain word works.
- Keep behaviour and Wails bindings unchanged when restyling a page.

## Demo mode

`npm run demo` in `frontend` serves the UI with made-up data from
[`frontend/src/demo`](../../frontend/src/demo), so it can be viewed and
screenshotted in a browser without the Go backend or real GPUs. Fixtures must
never contain real user names, host names, LAN addresses or keys. Add a fixture
to `transport.ts` when a page needs one; calls without a fixture return `null`.
