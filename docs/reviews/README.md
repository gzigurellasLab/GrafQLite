# Review records

This directory contains completed review records and their verification notes.
It is historical documentation, not an issue tracker or a list of unresolved
findings.

Each record should describe the finding, its impact, the implemented fix, and
the tests or checks that verified the resolution. Use a descriptive filename,
preferably including the review date, for example:

```text
YYYY-MM-DD-short-review-name.md
```

Open findings must be resolved before merge or tracked in the project's issue
and pull-request workflow with an owner and priority. Do not add an unresolved
finding here without an explicit decision to preserve it as a historical
review record.

## Records

- [2026-09-11 — MVCC clone isolation](2026-09-11-mvcc-clone-isolation.md)
