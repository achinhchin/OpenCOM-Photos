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
- 1px borders, 12px card corners, full-round chips and dock. Colour only for state and the one main action. **No background glow or aura.**
- Glass for floating things only (header, dock, dialogs, filter sheet, toasts): panel colour at 72–78% + `backdrop-filter: blur(18–22px) saturate(150%)`; dialog backdrop dim 45% + `blur(9px)`.

## Motion
One easing for UI: `cubic-bezier(0.32, 0.72, 0, 1)`; leaving uses `ease-in`.

ui1 (component motion, CSS + small JS):
- Anything appearing: opacity 0, 10px lower, `blur(7px)` → in focus, 280ms; list items 30ms apart, capped at 120ms.
- Closing dialog/menu/toast/action bar: opacity 0 + `blur(6px)`, 140ms ease-in (faster than opening). Run by JS before `close()` so Safari shows it.
- Popup open: from scale 0.94 + `blur(12px)`, 360ms. Large popup on phones = bottom sheet (420ms) leaving a 3rem strip to tap. Side sheet from the right, 340ms.
- `display`/`overlay` transitions need `transition-behavior: allow-discrete`.
- Tabs: highlight glides 360ms; on phones (< 640px) a floating round dock whose pill slides with a small overshoot and squash (`scale 1.22 0.8 → 0.9 1.1 → 1`, 360ms). Dock hides while the keyboard is open.

motion (page entrances, GSAP):
- Lenis smooth scroll (`duration: 1.1`) wired to ScrollTrigger.
- Hero heading word by word (`data-split`): from `y: 0.35em`, `blur(14px)`, 1.3s, stagger 0.08, `expo.out`.
- Section blocks `.reveal`: from `y: 20`, `blur(12px)`, 1.2s, `expo.out`, once at `top 92%`.
- Photo tiles: `ScrollTrigger.batch` on `.pre`: from `y: 28, scale: 0.96, blur(14px)`, 1.1s, stagger 0.07, `expo.out`. Newly loaded pages of results animate the same way. Cap the work: tiles beyond the first ~60 on screen just fade.
- Timeline: hour ruler lines draw (`scaleX 0 → 1`, 1.4s `expo.inOut`), hour labels blur in from the left.
- Always `clearProps: "filter"` after a blur tween. Animate transform, opacity, filter only.
- Motion stays on with `prefers-reduced-motion` (owner's choice); keep `prefers-reduced-transparency` support (solid panels instead of glass).
- Content must be readable with no JS (`.no-js` rule shows everything).

## Behavior
- Respond at once: skeleton tiles while loading, a spinner inside the pressed button.
- Overview first, detail on tap: a photo tile opens a viewer dialog (big image, time, event, floor, author, Download original, "Not you? Request removal").
- A tap outside any popup closes it. Touch targets ≥ 44px. 280px–2560px with no sideways scroll.
- Bulk actions (admin, and "request removal" for several photos) appear as a bar above the dock only when something is ticked.
- Thai first: UI labels in Thai with short English where natural (the event's own posts mix both).

## Pages
- `/`: hero (wordmark, date "12 ธันวาคม 2026 · อาคารวิศวฯ 100 ปี", photo count) → **Find me** call to action (pink) → filter bar (time range on the day's timeline, floor chips 1/2/4/5, event chips, author chips) → photo grid (justified rows or masonry by aspect ratio, `_400` thumbs, lazy).
- Timeline: a horizontal strip 09:00–16:30 with a photo-count histogram per 10 minutes; drag to select a range; the event slots from the schedule drawn as labelled bands.
- `/find`: selfie upload / camera capture → results grid with similarity order; note "รูปเซลฟี่ไม่ถูกเก็บไว้ (your selfie is not stored)".
- Viewer dialog, removal request sheet.
- `/admin/...`: same tokens, denser layout, ui1 tiles and bulk bar.
