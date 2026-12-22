# 4. Match media by external ID

Date: 2026-12

## Context

Titles differ between apps (years, punctuation, translations, remakes), so
matching by name produces false matches and false gaps.

## Decision

Reconciliation matches series by TVDB ID and movies by TMDB ID. Titles are
compared only inside an ID-matched series, to detect episode drift. Entries
without an ID are reported as unidentified. A source that could not be fully
read is never treated as proof that something is absent.

## Consequences

Misidentified Jellyfin items surface as orphans or missing items. Libraries not
managed by Sonarr or Radarr will appear as unmatched.
