# Audiobooks (design, 2026-12-25)

## Intent

Track audiobooks properly: narrator, length and listened time, with a
source to search. Today an audiobook can only be added as a normal book
with pages or percent.

## Approaches

1. **A third kind, Audiobook, in the books plugin (chosen by the owner).**
   Time and units are declared per kind, so listening time gets its own
   statistics and existing books stay untouched. Cost: a title both read and
   listened to is two entries, and a series holds only one kind.
2. A format of the Book kind. One entry per title, but the kind would then
   declare listening time for every book: finished print books would be
   flagged for a missing length unless the core learned formats.

Data source: **Audible's catalogue** (chosen by the owner over Hardcover,
which needs an account and a token, and over manual entry only). It is
unofficial: no key is needed, but Amazon's terms restrict automated access
and it can change without notice. Manual entries work without it.

## Design

- Kind `audiobook`, fields: author, narrator (a list), length (minutes),
  version (unabridged or abridged, because a store lists both under the same
  title), year, publisher, series, series number, summary, published.
- Progress: `listened` (duration, the default) or `percent`. No +1.
- Statistics: "Listening"; a completed audiobook counts its length, an
  unfinished one its listened time, never more than the length. "Pick one"
  can filter by length.
- Sources: Audible (audible.com), Audible UK, Audible Germany
  and Audible Japan (added at the owner's request), one source
  per store because the catalogues, ids and languages differ. Search covers
  title, author and narrator. No credential, 30 requests per minute.
- Mapping: the top categories become genres, the deeper ones tags. The
  subtitle is left out (it mostly repeats the series). A contributor credited
  as "Name - Translator" or "Name (翻訳)" is a translator, not an author.
- The store answers an unknown id with 200 and a product without a title:
  that is "not found".

## Out of scope

Chapters, importing an Audible library (needs a login), other stores,
pasting an Audible page address into the match dialog (its address has a
title segment before the id, which the pattern syntax cannot express; the id
itself works).

## Constraints

No core change, no migration: the contract already has duration progress and
time statistics (the movies plugin uses both).
