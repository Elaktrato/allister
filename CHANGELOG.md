# Changelog

All notable changes to Allister. Versions follow [semantic versioning](https://semver.org) (`vMAJOR.MINOR.PATCH`, release candidates `-rc.N`); while the major version is 0, a minor release may break compatibility.

How a release is cut: move the entries under "Unreleased" to a new `## vX.Y.Z - YYYY-MM-DD` section on `main`, run `scripts/release-check.sh vX.Y.Z`, then push an annotated tag (`git tag -a vX.Y.Z -m "Allister vX.Y.Z"`, `git push origin vX.Y.Z`). The Release workflow publishes the image and the GitHub release; its notes list every commit since the previous tag, grouped by Conventional Commit prefix. Details: [docs/ci.md](docs/ci.md#releases).

## Unreleased

### Added

- **Episodes per season.** The page of a show from TVmaze or TMDB now lists its seasons and how many episodes each has. Shows already in your library get the list in the background after the update, one show every 10 seconds. For running shows you are watching, the daily check for new episodes keeps it current (migration 00039, backup format 9).
- **New episodes of running shows arrive by themselves.** Once a day, Allister asks the source of every entry you are watching or reading whether there is more: a higher number of episodes, seasons, chapters or volumes is stored, and so is a changed air or release status. A number never goes down, and nothing else of the entry changes.

### Changed

- **Up next leaves out what you are caught up on.** When you have seen every episode so far of a show that still runs (1 of 1, for example), its card leaves the home page. It comes back when a new episode raises the total, or when the show ends, so that you can complete it. The entry stays in your list as Watching. The same applies to anime, manga and light novels.

### Fixed

- **Game covers imported from Yamtrack load again.** Yamtrack links IGDB's original images, which can be over 10 MB and were refused. Allister now uses IGDB's display size, also for games already in your list (migration 00038).
- **An image that is too large no longer keeps an entry unsynced.** Its link stays and the entry finishes, instead of being retried ten times after every start.
- **An image that no longer exists no longer keeps an entry unsynced either.** Allister still tries ten times over about half an hour, in case the image comes back, and then finishes the entry.

## v0.11.0 - 2026-12-31

Steam achievements with their unlock dates, progress that fills in when you complete something, and tidier cards (migration 00037, backup format 8).

### Added

- **Steam achievements with their unlock dates.** The Steam account import now also fetches the achievements of every game you have played. A game's page lists them, and the list shows how many you have ("23 / 50") as a column and on the cards. Steam's "Game details" privacy setting must be Public. An import takes about a minute longer per 60 played games.
- **Games with every achievement move to Played by themselves**, finished on the day of the last unlock, and stay there when later imports add playtime. Games already in your list move only when the import rule is not "Skip". A game you set back to Playing yourself stays there until it gets more achievements and you have unlocked them all.
- **Achievements in the year in review**: how many you unlocked and in how many games, the busiest month and the games you completed 100% that year.

### Changed

- **A shorter Edit dialog.** Status and rating share a line, only the progress you track is shown (picking another one under "Track by" swaps the field), and notes, review and tags are folded to one line each that shows what is in them. On a small screen the fields scroll while Save stays in view.
- **Completing an entry fills its progress.** Setting an entry to completed in the Edit or Add dialog now sets episodes, chapters, volumes and pages to their known totals, a percentage to 100% and an audiobook or movie to its full length. A progress value you change in the same save is kept, and a game's playtime is never touched. Bulk edit does the same, now including audiobooks and movies. Entries you completed earlier without any progress are filled when you save them again.
- **Tidier cards.** Each progress value has its own line with a short label (S, Ep, Ch, Vol, Pos), and empty ones are left out. Entries tracked in percent, audiobooks and movies now have a progress bar too.
- **A Steam import never moves a game out of Played**, also with "Always update" and the inactivity rule turned off. Before, such an import set it back to Playing.
- **Buttons have the same sizes everywhere**, on phones and on large screens. On the cards, the pencil and +1 now match; on a touch screen both still react to taps a little past their edge.

### Upgrading

- **Nothing to do.** Allister updates the v0.10.0 database when it starts. Coming from v0.7.0 or older, read the v0.8.0 notes below first.
- **Going back to v0.10.0** works on the same database: the achievements are hidden there, and a Steam import may set a completed game back to Playing.
- Backups are now format 8. v0.10.0 and older refuse them; backups of formats 1 to 7 still restore.
- The achievements arrive with the next Steam import.

## v0.10.0 - 2026-12-29

Goals with their own menu entry and a new look, and the calendar link where you look for it. No migrations; the backup format stays 7.

### Added

- **The calendar link is on the calendar page.** "Subscribe in a calendar app" shows the link for Thunderbird and other calendar apps with a Copy button, in every access mode. Until now it was only on Settings > Security, and Open mode did not show it at all.

### Changed

- **Goals have their own menu entry** next to Statistics and Settings, and a new look: a card per goal with a progress ring, whether you are ahead of or behind pace, what is left and the covers of what counted last. Setting one is a matter of picking tiles, with suggested targets.
- **Goals on the home page** moved to the top, as rings. Goals set for next year show there and under Goals before the year starts, while the current year has none.
- **Goals of past years are closed.** Goals can be set for the current year or later; those of a year that is over stay visible and can be deleted, but no longer changed.

### Upgrading

- **Nothing to do.** Allister starts on the v0.9.0 database as it is, without a migration, and your goals are kept. Coming from v0.7.0 or older, read the v0.8.0 notes below first.
- **Going back to v0.9.0** works on the same database, with your goals, those for next year included.

## v0.9.0 - 2026-12-25

Audiobooks, and lengths that read as hours and days. No migrations; the backup format stays 7.

### Added

- **Audiobooks.** The books plugin has a third kind, Audiobooks, with its own tab, narrators, length, version (unabridged or abridged) and series. Track the time you listened (`3:20:00`) or a percentage; the Statistics page counts it as Listening, a finished audiobook with its full length. Search the US, UK, German or Japanese Audible store by title, author or narrator, without an account or key, or add audiobooks by hand. The Audible catalogue is unofficial and may change without notice. Existing books are unchanged. Details: `docs/usage.md`.

### Changed

- **Lengths read as hours and days.** Runtimes, audiobook lengths, time-to-beat estimates and the time totals of Statistics and the year in review show `16h 57m` or `42d 3h` instead of minutes or a large number of hours. Forms still take minutes, and an hours goal stays in hours.

### Upgrading

- **Nothing to do.** Allister starts on the v0.8.0 database as it is, without a migration. Coming from v0.7.0 or older, read the v0.8.0 notes below first.
- **Going back to v0.8.0** works on the same database: your audiobooks are hidden there and show again after the next upgrade.

## v0.8.0 - 2026-12-24

The largest update so far: an optional password lock and several users, profiles, notifications, automatic backups, a year in review and goals (migrations 00024 to 00036, backup format 7). **Copy `allister.db` out of the data volume before upgrading**, see Upgrading below.

### Added

- **Profiles.** Every user can show a small read-only overview of their lists: per media type the counts per status and up to 12 covers of what they are currently on, and read-only lists with status tabs, cards or table, a title search, progress and score filters and sorting. A profile shows only the title, cover, status, progress, score and start and finish dates, never notes, reviews, tags, custom lists, series or settings, and nothing on it can be changed. Two switches on the new Settings > Profile, both off by default: **visible to accounts** (Accounts mode: every logged-in user can open `/u/<username>`) and **visible to anyone with the link** (a secret `/p/<token>` link that works without an account in every access mode; New link or switching off ends the old link at once). A profile shows titles in the visitor's own title language when they are logged in on this Allister (on a link page too), else in the owner's. Link pages are never cached, indexed or passed on as a referrer, and show only the covers of the rows they list. `ALLISTER_RESET_ACCESS` switches every profile link off; switching the access mode keeps them. Migration 00034. Details: `docs/usage.md`.
- **Accounts mode: several users.** A third access mode on Settings > Security (admin only, next to Open and Password): every person logs in with their own username and password and has their own library, lists, tags, goals, statistics, notifications, settings and calendar feed; a new user starts empty. Switching it on keeps today's library as the admin's (the first account). Settings > Users (admin only) lists users with their created date, last activity and number of entries (counts only, no titles), adds a user with an initial password, resets a user's password (ending their sessions) and deletes a user with all their data after typing the username. **Invite links** let a person choose their own username and password: one use, 7 days, cancellable, shown once. Every user has their own Security page (password, devices, calendar link). The login limit counts by address whatever the username. Every setting is each user's own: plugin switches (one user switching a plugin off hides it and pauses its jobs for that user only), source API keys (the environment keys are every user's default; a user's own key wins), plugin settings, time zone, appearance and uploaded fonts, notifications (each user's own queue, so one slow target delays nobody else), automatic backups with their schedule, upload target and secrets, and the replace restore. The admin's automatic backups stay in the root of `BACKUP_DIR`; every other user's go to `BACKUP_DIR/<username>/`, and a deleted user's folder is renamed to `.deleted-<id>-<username>`, never deleted. The login and invite pages use the admin's theme. Only the admin can send notifications and backup uploads to an address on the local network; `ALLISTER_PRIVATE_TARGETS=all` allows it for every user. Only the access mode, users, invites and the image cleanup are the admin's. Switching Accounts off needs the admin to be the only user. `ALLISTER_RESET_ACCESS` in Accounts mode reopens the instance for the admin without deleting anyone. Migrations 00032 and 00033. Details: `docs/usage.md`.
- **Optional password lock.** Settings > Security switches Allister from Open (the default, unchanged) to Password: one password (8 to 1024 characters), a login page, sessions that end after 90 days without use and at the latest a year after login, a device list with per-device logout, "Log out everywhere", password change and disabling with the current password. Wrong guesses are limited to 5 per 15 minutes per address (IPv6 per /64; `TRUSTED_PROXIES` sets which proxies to see through). `/healthz`, icons, `/static/` and the appearance stylesheet stay public; everything else needs a session. The calendar feed then needs the `?token=` link shown on the Security page. `ALLISTER_RESET_ACCESS=1` resets the lock on start. While Allister is still Open, a page opened from a public address or through a reverse proxy shows a sidebar note that anyone who can open it can use it. Backups never carry the password or sessions. Migration 00028. Details: `docs/usage.md`.
- **Sequel alerts.** A fifth notification type, "New sequel": once a week (the first check 10 minutes after start, or "Check now" under Settings > Notifications) Allister looks up the sequels of your newest finished anime and manga on AniList, one request per chain, and tells you about those not in your list. The first run sends one digest ("N sequels you don't have yet"), later runs name the new ones; each sequel is sent once, adult sequels stay hidden while adult content is hidden, and a run needs the switch on and a notification target. With a target already set, the first sequel check runs about 10 minutes after upgrading and sends one combined message. Migration 00027 remembers which were announced. Relations now also carry the target's release status and start date, so after this update "Update from source" may show a relations difference on older items; it is safe to accept.
- **New seasons of finished shows.** Once a week Allister now asks for the air dates of your completed TV shows. When a show gets a season after the one you finished (your season progress, else the season count it had when you added it), its episodes appear in the calendar and the calendar feed, and you get one "New season" notification (under the existing new releases switch): "Dark: season 3 starts 2 Mar 2027". Only seasons starting in the last 30 days (and after releases were switched on) or later are announced, so upgrading sends no history; shows numbered by year are left alone. The entry stays completed until you change it. Shows from TMDB now have air dates too, taken from TVmaze. Migration 00036 remembers which seasons were announced.
- **Needs attention.** A plugin's list links to `/{plugin}/attention` ("Needs attention (N)", only when N is above 0): entries that are completed without a rating, completed with progress below the known total, missing the length or total the statistics need, missing a cover or missing a year, grouped by problem with the cover, the title and what is wrong. Each row fixes it in place: pick a rating; set the progress to the total, set the total to the progress, or take the entry back out of completed; type the empty fields; fill the gaps from the item's source; or upload a cover. A fixed row disappears and the counts update. Fixes change only what their button says and count as manual changes.
- **Needs attention: "It's fine".** Every row can be marked as fine: that problem of that entry stops counting (page, header count) until "Show again" under "Show hidden"; a data change does not bring it back. Dismissals are stored (migration 00026) and part of the backup: **backup format 7** (see Changed for the backup format).
- **Logo, favicon and home-screen app.** Allister has a logo (a bookmark ribbon with an A on a rounded square in your accent colour), a favicon and a web app manifest, so you can install it on a phone's home screen and open it in its own window. The icons and the theme colour follow the appearance settings. No offline copy: it is the same online page.
- **Phone layout.** On a narrow screen the list and the cards show the +1 button as a large thumb target and the table keeps only the cover, title, progress and status; the installed app keeps clear of the notch and the home indicator.
- **Adding from the search in place.** "Add" on a search result opens the add dialog over the results, so you can add several items in a row without leaving the search. Saving closes the dialog and turns that result's button into "In your list ✓"; results already in your list show it from the start. Without JavaScript, or in a search for a series or custom list, the button still goes to the item page.
- **Year in review.** `/review/{year}` looks back at a calendar year per plugin (total time and units, top genres and the biggest climber, a month chart, top entries, ratings, repeat runs, goals) and across all plugins, with the Statistics page's numbers. The Statistics page links every year with a finished entry.
- **Share cards.** Every row of the year in review and the comparison have a card for sharing, shown in your theme and downloadable as a 1080 by 1350 PNG (or as a self-contained SVG with the font and local covers embedded) at `/review/{year}/share/{name}.svg`.
- **Remove an entry from the Edit dialog.** The Edit dialog now has a "Remove from library" button, so an entry can be deleted from the cards view, the home page and the item page too, not only from the table's trash icon or the bulk bar. It asks first; removing from the item page returns to the list.
- **Yearly goals.** `/goals` sets targets for a calendar year (finished entries, hours, units, or entries finished from the backlog), for everything or one plugin, with progress on the goals page, the home page and the Statistics page. Migration 00025.
- **Notifications.** Settings > Notifications sends short messages to a Gotify server, an ntfy topic or a webhook: new releases of the entries you follow (checked every 15 minutes, only releases after you switched it on), an import that finished or failed, background syncs that gave up (one digest an hour) and failed backups. Each type has its own switch, a test button sends one message at once, and the page shows the last delivery. Secrets are shown only as "set" and need re-entry for a new server; plain http is allowed only to your own network. A failed delivery is tried three times over about ten minutes, then dropped. The webhook contract is in `docs/usage.md`. Migration 00024 remembers which releases were announced.
- **Cleanup of unused images.** Allister deletes the files in its image folder that no item, series or person uses any more (left by removed entries, new matches, merges and restores) once a day, starting ten minutes after it starts. A file younger than 24 hours is never deleted, and a sweep waits while a restore runs. Settings > Backup shows the last result and has a "Clean up unused images" button (the admin's, in Accounts mode). The daily run also deletes uploaded font files that nothing uses.
- **Automatic backups.** Settings > Backup can write the universal backup on a schedule (daily or weekly, at a time of day in your time zone) to the backup folder (`BACKUP_DIR`, default `/backups`, a volume in the Compose file) and keeps the newest N (default 7). "Back up now" and a status with the last run, file, upload result, error and next run are on the same page. Retention only deletes files Allister named, after a new backup succeeded.
- **Upload to WebDAV or S3.** Each automatic backup can also be uploaded to a WebDAV folder (Nextcloud, ownCloud, Seafile, Synology, Storage Box) or an S3-compatible bucket (Backblaze B2, Wasabi, MinIO, AWS), with the same retention count on the target and a "Test the saved target" button. Targets must use https (plain http only to an address on your own network, when allowed). Secrets are stored like source credentials and never shown.
- **Encrypted uploads.** With a backup password, uploaded copies are encrypted (`.zip.enc`: PBKDF2-HMAC-SHA256 and AES-256-GCM in chunks); the file layout is documented in `docs/usage.md`. The restore form accepts an encrypted file and the password.
- **Replace restore.** Settings > Backup can replace the whole library with a backup instead of adding to it: after a confirmation that names what goes and what stays, Allister writes a safety backup (`allister-backup-YYYYMMDD-HHMMSS-before-replace.zip`) to the backup folder, then deletes and restores the library in one transaction, so a backup that cannot be restored completely changes nothing. Credentials, plugin settings and appearance are kept; the backup's time zone and list paging are applied.
- **Yamtrack Book CSV import.** The books plugin imports the `book` rows of the Yamtrack general export: an Open Library book (Yamtrack keeps its edition id) is matched to its Open Library work, keeping that edition's pages, publisher and cover; status, score, dates, page progress and notes come from the row. Hardcover and manual books become manual entries (Hardcover ones with a note) that you can match by hand with "Match to a source". Every other row is ignored, and a duplicated book is reported once.
- **CI: OWASP ZAP baseline scan of the running app.** The image job now runs ZAP's passive baseline scan against the built image, in Open mode and in Accounts mode as a visitor without a session; rule levels are in `scripts/zap-rules.tsv`, reports are the `zap-reports` artifact, and `scripts/ci.sh zap <image>` runs it locally. Details: `docs/ci.md`.

### Changed

- Go 1.27.5 (GO-2026-7052, GO-2026-7051, GO-2026-7049, GO-2026-7039 and more in `net/http`, its HTTP/2 server and `mime/multipart`); goose 3.30.2 and modernc SQLite 1.64.0; new base image digests and workflow actions.
- **Backups are format 7** (dismissed needs-attention problems, on top of format 6's yearly goals, including those of disabled or removed plugins). Older Allister versions refuse such a backup instead of silently dropping them; formats 1 to 7 still restore, a merge skips what exists already, and a replace restore replaces goals and dismissals too. (Breaking for downgrades.)
- **More reserved plugin ids.** `goals`, `review`, `stats`, `calendar` and `fonts` are core pages, so a plugin with one of these ids is refused (its pages would collide with them).
- **Data is stored per user underneath.** Items, lists, tags, series, goals, imports, settings and queued jobs now belong to a user (everything of an existing installation belongs to the first account). There is no visible change for a single user. Migrations 00029 to 00031.
- **Compact navigation on phones.** Below the sidebar's width (1024 px) the navigation is one slim bar with the logo, the current section and a **Menu** button; the menu opens a panel with every entry in a grid of two (three on wider screens) columns: Home, the plugins, Lists, your custom lists, New list, Statistics, Calendar, Settings and Log out. It works without JavaScript (a native disclosure); with it, Escape or a tap outside closes the panel. Large screens keep the sidebar.
- Migration 00035 adds an index for the cover check of profile link pages.
- **No "Note on ..." link on cards.** After a +1 in the cards view (and on the home page) the card no longer shows the "Note on Episode n" link, which crowded the card. The table view still offers it, and a unit note can always be added from the run's timeline.
- **The Statistics page's "This year" and "Last 12 months" follow your time zone**, like the home page and the year in review; they used UTC, so around New Year they could show the wrong year. The activity heatmap still uses UTC days.
- A series with no parts and no expected parts reads "No parts" instead of "0/0".

### Fixed

- Deleting the uploaded font that is your app font could, when the deletion failed halfway, leave the app font pointing at the deleted font, so the next uploaded font silently became the app font. The app font now goes back to the default first.
- Removing an entry that is not yours (or does not exist) from a custom list answers "Not found" instead of quietly doing nothing.
- The event links in the calendar feed started with `http://` even when the feed was fetched over https; they now use the same scheme as the calendar link on the Security page.
- "Update from source" and the merge page name each link with its host (or its whole address where the host is the same), so a link that moved under the same label no longer looks unchanged.
- "Update from source" and the merge page say "(new thumbnail)" when only the trailer's thumbnail changed, instead of showing the same link on both sides.
- **Notes above a lowered total.** A note on an episode, chapter or page stays editable and deletable after the total was lowered below it; it used to answer "Not found". The timeline no longer offers "Add note" on such a unit.
- **Own tags are saved together with the entry.** When the Edit dialog refuses a save (for example starting a show again that is still airing), the tags typed in it are no longer saved anyway.
- **Saving a series no longer waits for a restored cover URL.** A series cover that a backup restored as a URL was downloaded on every save of the series, for up to 20 seconds when the site did not answer. The save is now immediate and the cover is downloaded in the background.
- A custom list opened or searched at the moment it is deleted now answers "Not found" instead of an internal error (found by the ZAP scan).
- **Manga from AniList: "Update from source" works again, and new manga get their staff.** AniList staff came without their person id, so saving a manga's credits failed with "credit person needs a person id": "Update from source" was refused, and the background sync after adding a manga failed before storing the staff. Staff now carry their AniList id; a staff entry without one is left out. Manga added before this fix have no staff credits yet: an "Update from source" adds them.
- The table view no longer makes the whole page scroll sideways on a phone; only the table scrolls.
- **Hidden spoilers** are a button named "Spoiler" for screen readers, which no longer read the hidden text; links in them cannot be reached with Tab until revealed, and high contrast mode keeps them hidden. A revealed spoiler stays revealed.
- A link in a note or review whose address contains parentheses, such as a Wikipedia title, is no longer cut off at the first `)`.
- Editing or deleting a past run counts as a change of the entry, so "recently updated" and imports that compare dates see it.
- Merging two items keeps the import report's link to the entry, and merging an item that was deleted meanwhile answers "Not found" instead of an internal error.
- Creating or renaming a custom list to a name that another request takes at the same moment says that the name exists instead of an internal error.
- Downloaded covers are recognised by their content, not by the type the server claims: an error page labelled as an image is no longer stored as a cover, and an image with a wrong label is accepted.
- The duplicates page no longer pairs items that only share an empty external id.

### Security

- Every response now forbids framing (`X-Frame-Options: DENY`, `Content-Security-Policy: frame-ancestors 'none'`) and MIME sniffing (`X-Content-Type-Options: nosniff`) and sends `Referrer-Policy: same-origin`, so another site can no longer show Allister in a frame and trick clicks. Pages that set a stricter policy of their own (profile links, invites, share cards) keep it. See `docs/threat-model.md` (T11).
- Cover downloads also refuse NAT64, 6to4, Teredo, benchmarking and reserved address ranges.
- At most a few password checks run at once, so login attempts from many addresses cannot take every CPU. (T6)
- Large uploads (restore, import, cover, font) are refused with "Allister's disk is almost full" (507) while they would leave less than 512 MiB free on the data disk. (T7)
- A request has 5 minutes to send its body (an hour for a backup restore), so a client that trickles a body no longer holds a connection open. (T15)
- `/static/` no longer lists its directories; a directory path answers 404 (found by the ZAP scan).

### Upgrading

- **Back up the data volume first.** The upgrade runs migrations 00024 to 00036 on the first start; 00029 rebuilds the main tables. Stop Allister, copy `allister.db` out of the data volume and check the copy on the host (the image has no `sqlite3`): `sqlite3 allister.db 'PRAGMA foreign_key_check;'` should print nothing. If the database already has broken references, the upgrade stops with a message naming the tables and rows and changes nothing; repair or remove those rows, then start again.
- **Going back means restoring that copy.** An older Allister does not refuse the upgraded database but would show default settings. Backups made by v0.8.0 (format 7) cannot be restored in an older version.
- **Mount the backup folder.** The automatic backups write to `/backups` in the container (`BACKUP_DIR`). The bundled Compose file mounts the volume `allister-backups` there; with your own Compose file or `docker run`, add a volume or bind mount for `/backups` (ideally on another disk). Otherwise Docker creates an anonymous volume on the same disk as your data, which is easy to lose and no protection against a disk failure.
- **Nothing is locked or shared by the upgrade.** Allister stays Open, your library belongs to the first account, and profiles are private until you switch them on. If you already ran an unreleased build with the password lock or Accounts mode over https, those devices log in once more.

## v0.7.0 - 2026-11-27

### Added

- **Release status filter.** Anime, manga, light novels (AniList) and games (IGDB) store the title's own release status (finished, releasing, upcoming, hiatus, cancelled for AniList; released, early access, upcoming, cancelled, delisted, other for IGDB) and filter by it (`f.release_status`).
- **More AniList data for anime, manga and light novels.** Season (anime), country of origin and adult flag as filters; the community score and popularity shown on the item page and sortable (the community score never mixes with your own score); alternative titles, which the list search finds but which never become the displayed title; streaming links in the Links section; and all animation studios of an anime.
- **Banner and trailer.** The item page shows AniList's banner as a wide image and the trailer as a thumbnail with a play button that opens the video site (YouTube or Dailymotion) in a new tab. Both images are downloaded into the local image store like covers: nothing is loaded from a third-party host.
- **Hide adult items.** A per-plugin setting (Settings > Plugins > the plugin, `plugin.<id>.hide_adult`, off by default) leaves adult items out of the lists, the home page, the random pick, the calendar, Related and Recommendations and the search results. Their pages still open, and statistics still count them.
- **Update from source for a whole plugin.** The plugin's settings page asks the source about every sourced item in the background and fills only empty values and missing list entries; nothing you set is changed. Statistics you cannot edit (community score and popularity) are refreshed to the source's current value. It runs at the source's request rate without holding up other background work, shows its progress and result, stops at once when the source's credential is missing, and can be run again at any time. The single item's comparison page lists the new data as well.
- **Plugin authors:** `KindDef.alt_titles`, `banner`, `trailer` and `adult_field`, the reserved title language `alt`, and `ItemData.banner_url`, `trailer` and `links` (migration 00023); see [docs/plugins.md](docs/plugins.md).

### Changed

- **Studio is a list of animation studios.** An anime's studio field is now a list of all its animation studios (producers and licensors are left out) and its filter matches a whole studio name, like genres, instead of "contains". A stored single studio becomes a one-element list.
- **Backups are format 5** (banners, trailer thumbnails, trailers and links). Allister v0.6.0 and older refuse such a backup instead of silently dropping that data; formats 1 to 5 still restore, and a text value an older backup holds in a field that is now a list restores as a one-element list. (Breaking for downgrades.)

## v0.6.0 - 2026-11-25

### Added

- **Lists load more while scrolling.** The list pages (table and cards, and the Series tab) no longer stop after 100 entries with Previous and Next: the next 100 load when you scroll to the end, the address bar keeps only the filters, and bulk edit's page select-all becomes "Select all loaded". Settings > General > Lists switches back to **Split into pages** (setting `list_paging`, carried by the backup and restored only into an installation without its own). Without JavaScript a "Load more" link opens the next page.
- **Series with their own data and spin-offs.** A series has its own cover (upload or https URL, downloaded into the cover store), description, start and end day, a finished marker, the expected number of parts and plugin-declared fields (books: Volumes, Chapters, Author), plus an optional linked entry and a parent series for spin-off series (one level). Parts can be marked spin-off: they are numbered separately and not counted towards the series' progress. With expected parts set, 5 of 12 stays in progress. Removing the last part keeps a series that holds its own data. Backups carry all of it (series covers are archived) and are now format 4: older Allister versions (v0.5.0 and earlier) refuse them instead of dropping series data, formats 1 to 3 still restore (migration 00021).
- **Idle games pause on import.** The Steam account import reads each game's last play: a game not played for longer than a cutoff (Games settings, "Pause entries without activity for … days", default 30, 0 = off) is imported as, or moved to, Paused, and goes back to Playing once you play it again. While the rule is on (cutoff above 0), Played and Dropped games keep their status. "Update when the source is newer" now compares against the last play, so in that mode a re-import with nothing new leaves your edits alone (a game you set back to Playing yourself is paused again only once your change is older than the cutoff too); "Always update" still overwrites the status of the other games. Plugin authors: `ParsedEntry.LastActive` and `ImporterInfo.IdlePause` opt an account importer into this rule.
- **Ratings on cards.** List cards and the home page's cards show the entry's score ("★ 8") when it is rated; 0 is a rating and shows, an unrated entry shows nothing.
- **Clearer progress on cards.** When an entry follows several tracks, a card now separates them with " · " ("Season 2 · Episode 3 / 10"), and a secondary track you have not set yet reads "–" instead of 0 on cards and in the table. With manga now tracking volumes, manga cards read "Chapter 45 / 120 · Volume 5 / 12".

### Changed

- **Manga tracks Chapter + Volume.** Every manga follows chapters and volumes: +1 still adds a chapter, and a volume typed in the Edit dialog is saved (before, it was dropped while only chapters were active). Existing manga that tracked chapters only switch once at the first start (migration 00022 records it); a volume stored before shows again, and nothing is logged as activity. Backups record the switch (`progress_upgrades`), so restoring an older backup, also into a fresh install, gives its manga Chapter + Volume too. Chapter only and Volume only stay available in the Edit dialog.
- **Plugin authors: progress upgrades.** A kind can declare `progress.upgrades` (`{id, from, to}`) to move existing items from one allowed combination to a larger one once per installation; see [docs/plugins.md](docs/plugins.md).

### Fixed

- **Bulk edit of many ticked entries** no longer ends on a bare "request body too large" page: the bulk form takes far more entries, and beyond that answers with the form and a hint to use "Select all N matching".
- Cover downloads refuse a URL with userinfo (`user@host`), whitespace or a line break before making any request.
- **Plugin authors: `group_key` now needs a `primary_key`.** A manifest that sets `group_key` without a primary progress track is refused at load (it had no defined meaning). No bundled plugin is affected.
- **Calendar plugin select keeps keyboard focus** after you change it, and the grid no longer nests a second copy of itself in the page.
- **No empty `plugin=` in the calendar address** after choosing "All plugins".
- **Mark watched is no longer offered when it cannot change anything**, for example when your progress is already at the total and a stored release is numbered above it.
- **Clearer entry dialog for a still airing item** whose shown run is an earlier one: it says there is nothing to answer instead of asking to correct the current run with no button for it.
- **Pick filter links:** Clear filters also clears the length filter, and the view, sort, status and page links of a list keep it.

## v0.5.0 - 2026-11-17

### Added

- **Up next on the home page.** The home page's active cards (formerly In progress) name the next unit to watch, read or play (for example the next episode or page) and show "N aired" when stored schedules know of releases beyond your progress. The plugin lists' cards are unchanged.
- **Mark watched on the calendar.** Releases that have aired and lie beyond your progress get a check button in the month and week view that sets your progress to that release (season and episode where the item has both). It never lowers progress within a season (a new season restarts the unit count, and a season you never set counts as the first), a double click changes nothing, and it counts as activity in the statistics.
- **Calendar week view and plugin filter.** The calendar has a Month/Week toggle (the week starts on Monday, in your time zone) and a plugin select that narrows either view to one plugin.
- **No repeat run while airing.** An item with upcoming releases cannot be started again (button and "<Action> instead?" are hidden with a note; the request answers 422), so airings always belong to the first run. It can be started again once it has finished airing.
- **Pick one.** A button on each list draws one entry at random from the matching planned entries (or the status you filtered): title, cover, length and genres, with Roll again and Start. Games, movies, TV and anime also filter by length (for example under 90 minutes, or under 13 episodes); entries without that data are left out. The same filters as the list apply.
- **Update from source shows a comparison.** On a saved item, Update from source asks the source again and lists only what differs (each field, and titles, genres, tags, cover, relations and credits as a whole), with rows you have left empty ticked; it writes only the rows you tick. A blank source value never clears yours.
- **Bulk edit in every list.** Tick rows or cards (or the whole page, or every entry the current filter matches) and set their status, add them to a custom list or a series, add or remove own tags, or remove them from your library in one step. A confirmation names the count first and asks again if it changed; afterwards the list says how many changed and how many were skipped. Completed fills an empty finish date and the known totals.
- **Duplicates and merge.** Each plugin's list links to its possible duplicates (items sharing an id such as an ISBN, or the same title and year) when there are any; hide a pair with "Not a duplicate". "Compare & merge" there, or "Merge with…" on an item page, shows both items side by side: tick which details to take from the other item, then merge. Runs, notes, own tags, custom lists and the series place move to the item you keep, the other is removed, and adding or importing it again finds the kept item. Backups keep the merged identities and the hidden pairs. Backups are now format 3: older Allister versions refuse them, older backups (formats 1 and 2) still restore.

### Changed

- **Round checkboxes.** Every checkbox (bulk selection on cards and rows, filters, settings) is now a round ring in the theme's colours whose checkmark sticks out past the ring when ticked; it follows the accent colour, keeps a visible focus ring, honours reduced motion and forced colours.
- **Update from source no longer fills empty fields silently**: it always shows the comparison first and changes only what you tick.
- **Bulk changes do not count on the activity heatmap.** They appear in each run's timeline but, like imports and restores, are not counted as your activity in the statistics heatmap.

## v0.4.0 - 2026-11-16

### Added

- **Home page.** `/` shows every enabled plugin at once: In progress (cards with +1), Coming up (the next 7 days of releases), Series in progress and Recently updated; each section hides when empty.
- **Time zone setting** (Settings > General). The home page's Coming up and the calendar page group their days and show their times in your zone; empty uses `TZ`, else UTC. The calendar feed stays UTC.
- **Runs and Start again.** Every entry keeps each viewing, reading or playthrough as a run with its own status, rating, review, progress and dates. "Start again" (Rewatch, Reread, Replay, in each plugin's own words) begins a new run, and moving a completed entry back in the Edit dialog first asks whether to start a new run (Rewatch, ...) or correct the current one. A repeat shows a marker while active and "x2" once finished twice; a repeat you drop leaves the entry showing its last completed run. Earlier runs can only be completed or dropped, and edited or deleted from the run history. Statistics count every run.
- **Run timeline.** Each run in an entry's history has a collapsed, read-only timeline of its logged changes (progress steps and jumps, status and rating changes) with times in your time zone; imported and restored changes are marked. Plugins can declare an optional plural track label (`label_plural`).
- **Notes, reviews and unit notes.** The Edit dialog holds the entry's notes and the review of the current run (10,000 characters each; past runs' reviews are edited in the run history). Add a short note to a single unit (an episode, a page, ...) from a run's timeline or from the "Note on ..." link after a +1; notes show in the timeline at their unit. Notes and reviews take simple formatting: bold, italic, lists, https links and spoilers that stay hidden until clicked.
- **Own tags.** Label entries of any plugin with your own tags ("comfort", "with-partner") in the Edit dialog, with suggestions from your existing tags. Filter every list by them (any or all, `ut` / `ut_all=1`), show them as a table column, see them on the item page, and rename, merge or delete them under Settings > Tags. Names ignore case, also beyond ASCII.
- **Custom lists.** Collect entries of any plugin in your own named lists ("Kingdom Hearts" across games, manga and novels; "100% completed"), each with its own page of cards, a progress line ("6 of 14 done"), sorting by title, date added or status, or a manual order you arrange. Add entries from an item page (tick the lists), by searching your library on the list page, or straight from a plugin's search (the new entry lands as planned). The sidebar lists them under the plugins. Deleting a list keeps its entries; removing an entry takes it out of every list.

### Changed

- An entry's comment is now called notes. Notes longer than 10,000 characters are refused with a message instead of being cut silently. Existing entries become run 1 of their history (migration 00019).
- **Backups are format 2.** A backup now carries every run of an entry (with its progress, review, unit notes and change log), the entry's notes, your own tags and your custom lists. Older backups (format 1) still restore: each entry becomes its first run. Older Allister versions cannot read format 2 backups. Restoring a backup merges custom lists by name and adds nothing when repeated.
- **JSON export version 2.** The per-plugin JSON export's `comment` is now `notes`, and each entry gains `runs`, `user_tags` and `lists`; the top-level status, rating, progress and dates stay those of the run the list shows.

### Fixed

- A Google Books 403 with a key but no known reason is reported instead of retried.
- The import time estimate counts rows resolved by title as two requests.

## v0.3.0 - 2026-11-15

### Added

- **Series groups in every list.** Make any entry a series, add parts from your list or straight from a search (or as a manual entry), reorder them, take parts out, rename or delete the series (keeping or removing its entries). A **Series** tab shows each series with progress over its parts ("3/7"), a status derived from them, and expand/collapse; the other tabs mark parts with "2 · <series>". Books suggest the series name and place new parts by the series number. Series are kept in backups and the JSON export.
- **IMDb CSV import** in Movies and TV: the ratings and watchlist exports (English or German title types). Rated titles become Seen/Watched with their rating and date, watchlist titles Want to watch; episodes and games are ignored. Matched by IMDb id through TMDB (movies) and TVmaze, then TMDB (TV).
- **Letterboxd export import** in Movies: upload the ZIP from Letterboxd. Watched films, diary dates and rewatches, ratings, reviews and the watchlist are merged per film and matched on TMDB by exact title and year; anything ambiguous stays a manual entry you can match.
- **Google Books API key** in Settings > Plugins > API keys (optional; `GOOGLE_BOOKS_API_KEY` still works as a fallback).
- **Magazine** field for manga, filled from the official MyAnimeList API when a MyAnimeList Client ID is set (data courtesy of MyAnimeList).
- Imports can match rows without an id by an exact title and year search (`resolve_by_title` in the plugin contract); sources can declare an optional key (`key_optional`).

### Changed

- The books plugin's light-novel kind is labelled **Light novels** (only the label; entries, links and backups are unchanged).

### Fixed

- A refused Google Books key is reported as a key problem instead of an unusable answer or endless retries.
- A failed attach after adding into a series lands on the new entry with a notice instead of an error page.
- Restore notes name the series parts that were left out and why.

## v0.2.0 - 2026-11-15

### Added

- Yamtrack Manga CSV import in the manga plugin: the general Yamtrack export's manga rows resolve through AniList by MyAnimeList id; light novels stay in Books > Series.
- `GET /version` (JSON: version, commit, build date, Go version) and the version in Settings > General; the Docker build takes `VERSION`, `COMMIT` and `DATE` build args.
- GitHub Actions: lint (golangci-lint, gofmt, go mod tidy, go vet), govulncheck, tests with coverage, hadolint, actionlint, shellcheck, gitleaks, an image smoke test and Trivy scan, CodeQL, dependency review, OpenSSF Scorecard, mutation testing on `main` and `dev`, Dependabot, and a release workflow (multi-architecture image on GHCR with provenance, SBOM and cosign signature; binaries, SBOM and signed checksums on the GitHub release).
- `scripts/ci.sh` runs every check locally with the same pinned tools; `scripts/release-check.sh` checks a release before tagging.

### Changed

- Go 1.27.4 (GO-2026-6859, an HTTP/1 server crash in `net/http`); goose 3.29.0 and modernc SQLite 1.60.1.
- Opening an item that is not in your list by an alias (an IGDB slug such as `/game/igdb/celeste`) redirects to the source's canonical id, and adding it saves that id, so the same game is never added twice.
- Steam store refusals (401/403) are reported as the store being unavailable, not as a refused key; a bogus Steam appid is "not found" even without a key.
- A source credential that cannot be read answers with an error page instead of treating the source as unconfigured; all fields of a credential are saved together.
- The Docker build compiles on the build machine's platform and cross-compiles for the target, so linux/arm64 images build without emulation.
- "version" is a reserved plugin id (the `/version` route).

### Fixed

- Yamtrack imports (games, novels, manga): a row with an unknown status no longer hides a later valid row of the same title; game rows from `igdb` and `IGDB` are one game; long playtimes (over about 1,667 hours) are accepted.
- A match whose source answers with an unusable id is refused instead of saving an item whose page cannot be opened.
- Removing one source's keys no longer removes the keys of another source whose id starts with the same name.
- An over-long IGDB slug is refused instead of being cut to another game's slug.
- Steam games without an appid are reported as skipped rows.
- Request paths and request values are logged escaped, so an encoded newline cannot forge log lines.
- Game fields and recommendations: white-space-only text is dropped, recommendation links are https only.

## v0.1.0 - 2026-11-12

The first release, tagged by hand: the generic core with six media plugins (anime, manga, books, TV, movies, games), statistics, the calendar, appearance settings, the imports (Yamtrack, Yamtrack novel, Goodreads, AniList account, MyAnimeList XML, Steam account), JSON export and the universal backup with restore. See the GitHub release for the details.
