# Design brief

The photo site is a sister of [opencomcu2026.org](https://opencomcu2026.org): same fonts and palette. The structure and behavior come from the owner's **ui1** style (dark, calm, glass, blur in / blur out); page entrances come from the owner's **motion** style (GSAP + ScrollTrigger + Lenis: slow blur + small rise, never bounce). Plain HTML/CSS/JS, no build step, everything self-hosted (strict CSP: no inline scripts or styles, no third-party origins).

## Assets (already in `web/static/`)
- `css/fonts.css`: Baloo 2 (600/700/800), IBM Plex Sans Thai (400/600, Thai + Latin), JetBrains Mono (400). SIL OFL.
- `vendor/gsap.min.js`, `vendor/ScrollTrigger.min.js` (GSAP 3.15.1, standard no-charge license), `vendor/lenis.min.js` + `vendor/lenis.css` (Lenis 1.3.30, MIT). Globals: `gsap`, `ScrollTrigger`, `Lenis`.

## Tokens (CSS custom properties in `css/app.css`)
ui1's roles, filled with the event palette:

| Role | Value | Note |
|---|---|---|
| `--ground` | `#0d1838` | page background (darker than deep-midnight so photos pop) |
| `--panel` | `#142563` deep-midnight | cards (solid, 90%) |
| `--raise` | `#1b2f5e` deep-ocean | hover / inputs / skeleton |
| `--line` | `#304a8c` twilight-indigo | 1px borders |
| `--ink` | `#f4f1fb` | text |
| `--mute` | `#a5b4d6` | secondary text |
| `--sky` | `#a5c8f8` dreamy-sky | links, focus ring |
| `--blue` | `#3261b0` sapphire-blue | selected chips, timeline bars |
| `--lavender` | `#c1a3fb` moonlit-lavender | the brand gradient (with pink and sky) |
| `--pink` | `#fd8fab` lotus-pink | **the one main action** (text `#142563` on it) |
| `--coral` | `#c24a70` deep-coral | pressed main action |
| `--ok` / `--warn` / `--bad` | `#3fbf7f` / `#e8a93b` / `#ee6a66` | state only (admin) |

- Fonts: headings Baloo 2 700–800 (the rounded event look), body IBM Plex Sans Thai 400/600, numbers and times JetBrains Mono or `font-variant-numeric: tabular-nums`.
- Wordmark "OpenCom CU 2026 Photos" in Baloo 2 with a pink → lavender → sky gradient (`background-clip: text`), like the event logo.
- 1px borders, 12px card corners, full-round chips and buttons. Colour only for state and the one main action. **No background glow or aura.**
- Glass for floating things only (header, floating Filters button, dialogs, filter sheet, toasts): panel colour at 72–78% + `backdrop-filter: blur(18–22px) saturate(150%)`; dialog backdrop dim 45% + `blur(9px)`.

## Motion
One easing for UI: `cubic-bezier(0.32, 0.72, 0, 1)`; leaving uses `ease-in`.

ui1 (component motion, CSS + small JS):
- Anything appearing: opacity 0, 10px lower, `blur(7px)` → in focus, 280ms; list items 30ms apart, capped at 120ms.
- Closing dialog/menu/toast/action bar: opacity 0 + `blur(6px)`, 140ms ease-in (faster than opening). Run by JS before `close()` so Safari shows it.
- Popup open: from scale 0.94 + `blur(12px)`, 360ms. Large popup on phones = bottom sheet (420ms) leaving a 3rem strip to tap. Side sheet from the right, 340ms.
- `display`/`overlay` transitions need `transition-behavior: allow-discrete`.
- Header: plain links; the gliding tab highlight and phone dock were removed with the one-page redesign (2026-12-14).

motion (page entrances, GSAP):
- No smooth scroll and no per-photo scroll entrance: the owner found both felt laggy (2026-12-14). Lenis was removed; the browser's own scroll is used.
- Hero heading word by word (`data-split`): from `y: 0.35em`, `blur(14px)`, 1.3s, stagger 0.08, `expo.out`.
- Section blocks `.reveal`: from `y: 20`, `blur(12px)`, 1.2s, `expo.out`, once at `top 92%`.
- Photo tiles appear at once (no scroll entrance).
- Timeline: hour ruler lines draw (`scaleX 0 → 1`, 1.4s `expo.inOut`), hour labels blur in from the left.
- Always `clearProps: "filter"` after a blur tween. Animate transform, opacity, filter only.
- Motion stays on with `prefers-reduced-motion` (owner's choice); keep `prefers-reduced-transparency` support (solid panels instead of glass).
- Content must be readable with no JS (`.no-js` rule shows everything).

## Behavior
- Respond at once: skeleton tiles while loading, a spinner inside the pressed button.
- Overview first, detail on tap: a photo tile opens a viewer dialog (big image, time, event, floor, author, Download original, "Not you? Request removal").
- A tap outside any popup closes it. Touch targets ≥ 44px. 280px–2560px with no sideways scroll.
- Bulk actions (admin, and "request removal" for several photos) appear as a floating bar only when something is ticked.
- English only (owner, 2026-12-14). The Thai font stays loaded because photographer names may be Thai.

## Pages (redesign 2026-12-14)
- `/`: slim hero (wordmark, "12 December 2026 · Engineering 100th Anniversary Building", photo count), then two columns: main (zoomable timeline, active-filter chips + "Clear all", justified photo grid) and a **right sidebar** (>= 1024px) with the filters. Below 1024px the same panel opens as a bottom sheet from a floating "Filters" button.
- Filters panel: **Find me** (selfie: choose / take; face picker for group photos; matches kept in memory only, never in the URL; "Request removal…" selects photos for a removal request), **Where** (tree: Floor > its activities, tri-state boxes with counts, "Other on floor N" and "Not tagged yet" nodes; leaves are ORed by the API, `place=`), **Photographer**.
- Timeline: per-minute histogram 08:00–17:30, one lane per floor with event bands (same-time events share a band). Zoom with pinch, Ctrl + wheel, Safari gestures, two-finger touch, or the +/− buttons, anchored at the pointer; scroll sideways when zoomed. A plain vertical wheel always scrolls the page. Drag (mouse) or the handles (touch) pick a range; "Use this range" takes the visible window.
- `/find` redirects to `/#face`. The header has "Find me" (and "Admin" when logged in); no phone dock.
- Viewer dialog, removal request sheet.
- `/admin/...`: same tokens, denser layout, ui1 tiles and bulk bar.
