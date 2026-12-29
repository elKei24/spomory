# Repository rulesets

The same protection as navlog and sangre-vlc, exported in GitHub's ruleset
format. GitHub offers rulesets on public repositories and on private ones with
GitHub Pro only; this repository is private, so make it public or upgrade
first.

Import each file under **Settings → Rules → Rulesets → New ruleset → Import a
ruleset**:

- `protect-main.json`: no deletion or force-push of `main`, linear history,
  changes only through squash-merged pull requests with all review threads
  resolved, and the CI checks "Vet, test, build image" and "Validate PR title"
  green.
- `tags-immutable.json`: release tags cannot be moved or deleted (repository
  admins may bypass).

Also under **Settings → General**, as in the other repositories:
squash merging only, default commit message "Pull request title and
description", delete head branches after merge, and allow auto-merge.
