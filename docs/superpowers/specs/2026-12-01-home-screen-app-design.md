# Home-screen app and favicon (design, 2026-12-01, approved)

Part 1d of issue #37. Small change.

## Intent

The owner wants to install Allister on the phone's home screen and use it
like an app, mainly for a quick +1, and Allister needs a favicon. Online
only (owner): no offline copy.

## Goals

- **Installable:** a web app manifest (`/manifest.webmanifest`: name
  "Allister", short name, `display: standalone`, start URL `/`, theme and
  background colour from the active appearance, icons 192, 512 and a
  maskable 512) linked from every page; `apple-touch-icon` for iOS.
- **Logo (owner chose A):** a bookmark ribbon with an "A" cut out, on a
  rounded square in the active theme's accent colour. One SVG source
  drawn by Allister; PNG sizes rendered by Go's standard library at
  request time (or once at start) from the same geometry; no new external
  files to pin or license.
- **Favicon:** `<link rel="icon" type="image/svg+xml">` plus `/favicon.ico`
  (a PNG-in-ICO, 32 and 16) for older browsers; the small sizes use the
  simplified ribbon without the "A" (as in the mockup).
- **Theme colour:** `<meta name="theme-color">` from the active
  appearance (light and dark variants for the system preset).
- **Phone layout:** on narrow screens list rows and cards show a large +1
  target and drop secondary columns, so a +1 is one thumb tap; the
  standalone window gets safe-area padding.

## Non-goals

- Offline use, a service worker, push notifications (notifications go
  through Gotify/ntfy/webhook).
- A logo editor or a choice of logos.

## Anti-goals

- Inline scripts or styles; colours outside theme tokens in templates
  (the icon's colours are computed from the appearance tokens like the
  share cards).
- New dependencies or unpinned assets.

## Approaches

- **Installable web app without a service worker (chosen):** gives the
  icon and full-screen window with nothing that can serve stale data.
- Offline web app with a service worker and a local copy: owner declined.
- Plain bookmark: no app icon or standalone window.

## Left to the builder

- Exact icon geometry (follow the mockup's option A), PNG rendering
  approach, caching headers, the narrow-screen layout details within the
  existing styles; tests for the manifest JSON, icon sizes and types,
  the favicon links on every page, and the CSP-safe markup.
