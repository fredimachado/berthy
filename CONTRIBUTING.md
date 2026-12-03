# Contributing to Berthy

## Release notes

Use the `release-note` fence in the pull request template to describe what changes for operators. Cover CLI, API, manifest, or automation behavior as applicable. Use `NONE` as the entire block for internal-only changes.

Use `upgrade-action` for steps operators must take. Include any required order, such as upgrading the agent before applying a manifest that requires a newer version. Both blocks accept Markdown. Close each fence and use a longer outer fence if the text contains a fenced code example.

Release notes show upgrade actions first. A PR with no completed, nonempty blocks and a direct commit both appear under **Other changes**.
