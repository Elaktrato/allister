# Sequel alerts (design, 2026-12-01)

Issue #38. Builds on notifications (1c): the alerts are delivered through
the same target (Gotify, ntfy or webhook).

## Intent

The owner wants to hear about a sequel to something they finished without
having to look for it or flag anything per entry. Anime and manga only
(owner: "a is more than enough"), the source being AniList, which lists a
sequel usually as soon as it is announced. TV seasons, movie collections,
games and books are out.

## Goals

- **What counts (owner):** a relation of kind `sequel` only. Side stories,
  spin-offs, recaps, alternatives and the rest ("other") never alert.
- **When (owner):** once per sequel, when Allister first finds it. The
  message says what the source knows: announced / not yet released, or the
  start date when known. No second alert when it starts.
- **Which entries are checked (owner chose approach A):** entries whose
  display run is Completed, of kinds whose source returns relations, but
  only the **end of each chain**: an entry is skipped when one of its stored
  sequel relations points to an item that is in the library (an item with
  an entry, any status, matched by source id or alias).
- **How:** a weekly background check that asks the source again for each
  chain end (one `Details` request each, paced through the existing job
  queue at the source's declared rate, so other work runs between them),
  stores new relations with the existing fill-only rule (append what is
  missing, never change or remove what is stored), then alerts for every
  sequel relation whose target is not in the library and was never
  alerted.
- **Manga sequels are kept:** the AniList mapping currently drops every
  relation of a manga/novel item except its source; it keeps `sequel` (and
  `prequel`, for symmetry) too. Existing manga get them on the first check.
- A new notification type **"New sequel"** (`sequel`) with its own switch
  in Settings > Notifications, on by default like the others.

## Non-goals

- TV, movies, games, books (no or poor source data; possible later per
  source).
- Side stories, spin-offs and other relation kinds.
- A second alert when an announced sequel starts.
- An in-app inbox or a "sequels you don't have" page (the item page
  already shows relations).
- Per-entry opt-in or opt-out flags.

## Anti-goals

- The same sequel alerted twice (restarts, re-checks, a sequel reached from
  two finished entries).
- A flood when the feature first runs on an existing library.
- Hammering AniList: the check must never ask more than once per chain end
  per week, nor faster than the source's pace, nor hold up imports, syncs
  or the user's own requests.
- Changing anything the owner edited (fill-only).
- Media words in core: the check is generic (any plugin whose source
  returns `sequel` relations); "anime"/"manga" live only in plugins and
  docs.

## Constraints

- Standard library only; reuse `internal/jobs` (paced queue with plugin
  gate), the fill-only update (`FillFromSource` rules), `internal/notify`.
- One migration (next is 00027) for the "already alerted" record.
- Disabled plugins are skipped (their jobs are paused anyway); a sequel
  whose kind belongs to a disabled plugin does not alert.
- No inline scripts; colour tokens only.

## Approaches

- **A. Weekly re-check of chain ends (chosen by the owner).** Uses the
  existing queue, fill rule and notifications; one request per chain end
  per week.
- B. Only detect when Allister already talks to the source (sync, import,
  Update from source): no extra requests, but completed items are rarely
  asked again, so announcements would mostly be missed.
- C. Re-check every completed entry weekly: simpler, but asks about every
  earlier season of a long series for nothing.

## Decided parts

- Chain-end selection, fill-only relation update and alerting as above.
- The alert text: "<finished title>: sequel <sequel title> was announced
  (not yet released)" or "… starts <date>" / "… is out" depending on the
  source's status and start date (labels from data, not hard-coded media
  words). All sequels found in one weekly run are combined into one
  notification (like releases), listing up to 20 and "and N more".

## Claude's calls (for the owner to check)

- **First run:** sequels that are already stored and missing from the
  library when the feature first runs are sent as one digest ("N sequels
  you don't have yet"), not one message each; after that only new ones.
  Restoring a backup into a new install would repeat that one digest.
- **Already alerted** is recorded per target item (source + source id) in
  a small table; it is not in the backup (like the release record). Adding
  the sequel to the library and removing it later does not alert again.
- **Schedule:** every 7 days since the last run (stored in settings, so a
  restart does not reset it), first run 10 minutes after start when none
  is recorded. A "Check now" button and "last check: date, N asked, N new"
  line in Settings > Notifications next to the switch.
- **Failures:** a chain end whose request fails after retries is skipped
  until the next week; these give-ups do not count toward the "Sync
  failed" digest (they are not syncs of the owner's data).
- **Switch off:** while "New sequel" is off the weekly check does not run
  at all (no requests); turning it on runs the first check (with the
  digest rule above only if no check ever ran).
- Webhook `event` value `sequel`.

## Builder-check answers

- **Status and start date of a sequel (Claude's call).** The AniList
  relation node also asks for the node's status and start date and the
  plugins map them into the relation summary's `Fields` (the plugin's own
  release-status and date/year fields; no contract change, `ItemSummary`
  already carries `Fields`). The weekly check stores them with the new
  relations (fill-only: an existing relation gets its missing fields, as a
  list item it is never removed). When a sequel has neither (an older
  stored relation the source no longer lists), the text says only "a
  sequel, <title>, is listed". No extra request per sequel.
- **Recognising a sequel (answered).** Relation kinds are already
  normalised by the plugins to `source`, `adaptation`, `sequel`,
  `prequel`, `other` (handoff); core compares with the normalised
  `sequel`, which is not a media word. No contract change.
- **First run (Claude's call).** Each completed weekly run sends at most
  one message. The first run that completes (all its chain ends asked or
  given up) titles that message "N sequels you don't have yet" instead of
  "New sequel"; a run that finds nothing sends nothing. "A run completed"
  is recorded in settings when its alert step finishes; an interrupted run
  (restart) starts over at the next start and is still the first run.
- **Hidden adult titles (Claude's call).** When the plugin hides adult
  titles, an adult sequel is not alerted (notifications leave the device)
  and not recorded, so it alerts once hiding is turned off.
- **Sequel of a kind without an enabled plugin (Claude's call).** Not
  alerted and not recorded; it alerts in the first run after that plugin
  is enabled.
- **Delivery failure (Claude's call, same as releases).** A sequel is
  recorded as alerted when its message is handed to the notifier; a
  delivery that fails after the notifier's retries is not resent (the
  settings page shows the failed delivery).

## Left to the builder

- Where the chain-end query lives (`internal/library`), the job kind and
  payload, how the fill-only relation update is invoked for relations
  only, the settings keys, the notification wording within the rules
  above, tests (chain-end selection, alias match, dedupe across two
  finished entries, first-run digest, switch off means no requests,
  disabled plugin, manga mapping keeps sequels, fill-only never removes).
