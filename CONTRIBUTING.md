# Contributing to Berthy

Agents and people changing the code follow [AGENTS.md](AGENTS.md): how to test, commit and push.

## Release notes

Use the `release-note` fence in the pull request template to describe what changes for operators. Cover CLI, API, manifest, or automation behavior as applicable. Use `NONE` as the entire block for internal-only changes.

Use `upgrade-action` for steps operators must take. Include any required order, such as upgrading the agent before applying a manifest that requires a newer version. Both blocks accept Markdown. Close each fence and use a longer outer fence if the text contains a fenced code example.

Release notes show upgrade actions first. A PR with no completed, nonempty blocks and a direct commit both appear under **Other changes**.

## Release signing key (maintainers)

`berthy setup` installs a downloaded agent only when the release's `checksums.txt.sig` signs its `checksums.txt` for that
version with a public key built into the CLI (`internal/releasesig`). The release workflow signs with the Ed25519 seed in the
repository secret `RELEASE_SIGNING_KEY`. A tag push fails before publishing when the secret is missing, or when the keys the
tagged code embeds do not verify the signature.

Setting it up once:

1. On a machine you trust, generate an Ed25519 key pair. `go run ./internal/releasesig/cmd/releasesign keygen` prints a new
   seed and its public key, one base64 line each, and writes no file. Do not save its output in the repository or in a log.
2. Store the seed line, the base64 of the 32-byte seed, as the repository secret `RELEASE_SIGNING_KEY` (Settings, Secrets and
   variables, Actions). The secret holds only the seed, not the 64-byte private key.
3. Add the public key line to the `parseKeys` call in `internal/releasesig/releasesig.go`, as one string argument, and merge
   that change before tagging. A CLI accepts only the keys compiled into it. The same change updates e2e scenario
   67-setup-preflight: its release CLI then gets past the key check, so it expects `cannot fetch release v9.0.0 asset`
   instead of the no-key refusal.
4. Run the release workflow by hand first. The dry run signs with a key of its own, so it does not need the secret. Then push
   the tag. That release is the first signed one. Earlier releases have no `checksums.txt.sig`, and only CLIs of their own
   versions download them.

Replacing the key: add the new public key to `parseKeys` and replace the secret before the next tag. A CLI checks only the
release of its own version, so removing the old public key affects only CLIs built after the removal. Remove it at once if
the old seed may have leaked.
