# Adding from search in place (design, 2026-12-01, approved)

Small change.

## Intent
The owner searches and adds several items in a row. Today "Add" on a search result is a link to the item page, where the add dialog opens; each add costs two page loads and a trip back to the search.

## Goals
- "Add" on a search result opens the existing add dialog over the search results (same fields and validation), keeping the query, results and scroll position. Without JavaScript the link still goes to the item page.
- Saving closes the dialog and stays on the search; the result's button becomes "In your list ✓", linking to the item. Cancel only closes the dialog.
- A result already in the list shows "In your list" from the start (as far as the search already knows).
- Errors (invalid input, source unavailable) show inside the dialog as on the item page.
- Opening the dialog costs the one Details request the item page makes today (cached as today).

## Non-goals
A separate quick-add form; adding without the dialog; bulk add.

## Approaches
- Reuse the add dialog over the search page (chosen; one sensible way: same fields, checks and code path).
- A new compact quick-add form: duplicates validation and drifts.

## Left to the builder
How the dialog knows it was opened from search (a parameter on the add URL so the success response closes the dialog and swaps the result's button out-of-band instead of redirecting); htmx rules from AGENTS.md (no focused-input swaps).
