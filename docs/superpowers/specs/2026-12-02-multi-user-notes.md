# Multi-user (issue #33, project 2): notes so far (draft, not approved)

Brainstorming paused at the owner's request after project 1 (password
lock). Nothing here is designed or approved yet; resume the conversation
from the open question at the end.

## Decided by the owner

- Friends may get accounts later, only if that comes about; Open stays the
  default, the single-password lock (project 1) stays available.
- Accounts mode: login screen with username and password, never email.
- Each user starts with empty lists; nobody sees another user's lists by
  default.
- Sharing (owner chose C): a user's profile link, with two separate
  switches, both off by default: visible to accounts on this Allister;
  visible to anyone with the link (secret part, "New link" revokes). The
  profile page shows a small overview of the user's lists.
- Every setting is per user (plugins and API keys, theme, notifications,
  automatic backups of their own data, title language, time zone).
- Accounts are created by the admin only (owner chose A): the admin
  creates users or invite links; no public sign-up.

## Claude's calls so far (for the owner to check)

- Access settings (mode, invite links) stay admin-only; each user changes
  their own password and manages their own devices.
- Turning accounts mode on makes today's library the admin account's data
  (user 1 from project 1), with a username added.
- Invite links: single use, expire after 7 days, can be cancelled.
- The admin can reset a user's password and delete an account with its
  data, but cannot view a user's lists without their profile link.
- Profile overview: per media type a block with counts per status, a row
  of covers of what the user is currently on, links into read-only lists;
  no settings or private notes.

## How to build it (owner chose A)

Next step when resuming: write the full design from these notes (builder
check, then the owner's approval), then the plan.

Options that were weighed:

- **A. Everything per user, items included (chosen by the owner):** every
  library table gains the owning user; all existing features (edits,
  manual items, series, merges, stats, review, needs attention, sequel
  alerts) keep working per user; covers deduplicated on disk by content.
- B. Shared items with per-user overrides: less duplicate fetching, much
  riskier (edits leaking between users, new sharing rules for series,
  merges, manual items).
- C. One database per user: clean isolation, awkward for jobs, schedules
  and profile views.

Correction made in the conversation: item data was first described as
shared; A makes items per user because users can edit item details.
