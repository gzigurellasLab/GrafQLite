# Issue tracker: GitHub

Issues and specs for this repo live as GitHub issues in
`gzigurellasLab/GrafQLite`.

Use `gh api` (REST) for all operations. Cloud agent sessions refuse GraphQL, so
`gh issue`, `gh pr`, and `gh repo view` fail there; the REST calls below work
both in the cloud and locally. `gh` fills in `{owner}` and `{repo}` from the git
remote.

## Conventions

Write multi-line bodies to a file outside the repo and pass it with
`-F body=@<file>`.

- **Create an issue**: `gh api repos/{owner}/{repo}/issues -f title="..." -F body=@<file> -f "labels[]=ready-for-agent"`. The response has both `number` and `id`.
- **Read an issue**: `gh api repos/{owner}/{repo}/issues/<n>` and `gh api "repos/{owner}/{repo}/issues/<n>/comments?per_page=100"`.
- **List issues**: `gh api "repos/{owner}/{repo}/issues?state=open&per_page=100" --jq '.[] | select(.pull_request | not) | {number, title, labels: [.labels[].name]}'`. Filter with `&labels=<a>,<b>`. This endpoint also returns pull requests, hence the `select`. For more than 100, repeat with `&page=2`, and so on.
- **Database id**: sub-issue and blocking calls take an issue's `id`, not its number: `gh api repos/{owner}/{repo}/issues/<n> --jq .id`.
- **Make an issue a sub-issue of a parent**: `gh api repos/{owner}/{repo}/issues/<parent>/sub_issues -F sub_issue_id=<child-id>`.
- **Blocking**: `gh api repos/{owner}/{repo}/issues/<child>/dependencies/blocked_by -F issue_id=<blocker-id>`. A ticket is unblocked when every blocker is closed.
- **Count open blockers**: `gh api repos/{owner}/{repo}/issues/<n>/dependencies/blocked_by --jq '[.[] | select(.state == "open")] | length'` (0 means startable).
- **Comment**: `gh api repos/{owner}/{repo}/issues/<n>/comments -F body=@<file>`.
- **Add a label**: `gh api repos/{owner}/{repo}/issues/<n>/labels -f "labels[]=<label>"`.
- **Remove a label**: `gh api -X DELETE repos/{owner}/{repo}/issues/<n>/labels/<label>`.
- **Close**: comment with the explanation first, then `gh api -X PATCH repos/{owner}/{repo}/issues/<n> -f state=closed -f state_reason=completed` (`not_planned` for `wontfix`).

File issues only in this repo, never in `mattpocock/skills`.

## Pull requests as a triage surface

**PRs as a request surface: no.** _(Set to `yes` if this repo treats external PRs as feature requests; `/triage` reads this flag.)_

Issues and PRs share one number space. An issue response with a `pull_request`
key is a PR.

## When a skill says "publish to the issue tracker"

Create a GitHub issue.

## When a skill says "fetch the relevant ticket"

Read the issue and its comments, as above.

## Wayfinding operations

Used by `/wayfinder`. The **map** is a single issue with **child** issues as tickets.

- **Map**: an issue labelled `wayfinder:map`, holding the Notes / Decisions-so-far / Fog body.
- **Child ticket**: a sub-issue of the map, labelled `wayfinder:<type>` (`research`/`prototype`/`grilling`/`task`).
- **Frontier**: list the map's children with `gh api "repos/{owner}/{repo}/issues/<map>/sub_issues?per_page=100" --jq '.[] | select(.state == "open" and (.assignees | length) == 0) | {number, title}'`, then take the first, in map order, with no open blockers.
- **Claim**: `gh api repos/{owner}/{repo}/issues/<n>/assignees -f "assignees[]=$(gh api user --jq .login)"`, the session's first write.
- **Resolve**: comment with the answer, close the issue, then add a context pointer (gist + link) under the map's `## Decisions so far` heading (`gh api -X PATCH repos/{owner}/{repo}/issues/<map> -F body=@<file>`).
