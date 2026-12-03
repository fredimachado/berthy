---
name: berthy
description: Deploy and operate apps with Berthy, a single-binary deploy tool that runs image apps on Docker Swarm and Compose apps on your own servers. Use this skill whenever the repository has a berthy.yml (or a .berthy directory), whenever the user mentions Berthy, and whenever they ask to deploy, roll back, restart, read logs, check health, set secrets, back up, restore or set up a server in a project that uses it. Also use it before writing or editing berthy.yml, an overlay such as berthy.prod.yml, or a Compose file that Berthy deploys. Berthy is new and not in your training data, so read this before you guess a manifest key, a command or a flag.
---

# Berthy

Berthy is one binary. On a server it runs as the **agent**, next to Docker. On a
laptop or in CI it is the **CLI**, which talks to the agent over a private
network with a token. What should run is written in a **manifest** in the
repository: `berthy.yml`, plus one overlay per environment such as
`berthy.prod.yml`.

Three words come up in every command:

- A **project** is one manifest (`project: todo`).
- An **environment** is one target of it, such as `prod` or `dev`. Every command
  that talks to an agent names one with `-e prod`, or reads `BERTHY_ENV`. There
  is no default, and a missing `-e` exits `2`.
- An **app** is one thing Berthy runs. `kind: image` is a Swarm service made from
  a registry image. `kind: compose` is a Compose project made from a Compose
  file in the repository.

Berthy does not build images. CI builds and pushes them, and Berthy deploys an
image that already exists.

## Look it up, never guess

The installed binary is the reference that matches the installed version. A
manifest key you remember from somewhere else is probably wrong, and Berthy
refuses a manifest with an unknown key.

| To learn | Run |
| --- | --- |
| Every manifest key, with type, default and meaning | `berthy docs` |
| One section of that | `berthy docs roles` (sections: `top`, `registries`, `secrets`, `apps`, `roles`, `hooks`, `jobs`, `backups`, `destinations`, `state_backup`, `probes`, `peers`, `alerts`, `telemetry`, `ingress`) |
| The manifest as a JSON Schema | `berthy config schema`, or `berthy config schema --overlay` for an overlay |
| Whether the manifest is valid | `berthy config validate -e ENV` |
| The merged manifest, and which file set each value | `berthy config show -e ENV --origin` |
| The CLI version | `berthy version` |
| Which environments this machine knows, and whether each token variable is set | `berthy context list` |

None of these needs an agent or a token. Run `berthy docs <section>` before you
write that section of a manifest.

Only `ps` answers `--help`. Every other command refuses a flag it does not
read and exits `2`, so `berthy deploy --help` teaches you nothing. Use the
command list at the end of this file.

Most commands take `--json` and then print exactly one JSON object. Use it when
you need to read a result, instead of parsing the text.

## Rules

Each of these exists because the natural move does damage here.

**Keep secret values and tokens out of your hands.** Never put one on a command
line, in a file, in `echo`, or in your reply. Never print the variable that
holds a token. A value typed into a command lands in shell history and in this
conversation.

- For a password nobody needs to know, run `berthy secret generate NAME -e ENV`.
  The server makes the value and nothing ever prints it.
- For a value the person holds, such as a registry token or an API key, ask them
  to run `berthy secret set NAME -e ENV` in their own terminal. It asks at a
  hidden prompt.
- To see what is stored and what a deploy still needs, run
  `berthy secret list -e ENV --manifest-dir .`. It prints names only.
- The one exception is a token that `berthy setup` prints. See "Setting up a
  server" below.

**Look before you change.** Run the command with `--dry-run` first, read the
plan, and show the person what it will do. A dry run changes nothing and is
never held for approval. Add `--diff` to a deploy dry run for a field by field
comparison with what runs now.

**Read the exit code.** It says what happened, and three of the codes are not
failures.

| Code | Meaning | What you do |
| --- | --- | --- |
| `0` | Done | Carry on. |
| `1` | Failed or refused | Read the message. For a failed deploy, read `berthy diagnostics <operation id> -e ENV` before anything else. |
| `2` | The command line is wrong | Fix the flag or add `-e`. Nothing was sent. |
| `3` | Held for approval | Stop. Give the person the approval id and tell them to run `berthy approve <id> -e ENV`. Do not retry and do not look for another way to make the change. |
| `4` | The outcome is unknown | The operation may still be running. Do not run it again. Check with `berthy history <app> -e ENV` and `berthy describe <app> -e ENV`. |
| `5` | A `--dry-run --detailed-exitcode` preview found changes | Deploy if that is what was asked. |
| `130` | Interrupted locally | The operation may continue on the agent. Treat it like `4`. |

In a script, `cmd || rollback` fires on `4` and `130` too. Check the code
explicitly before rolling back.

**A held change is working as designed.** On a protected environment, a change
asked for with an agent token waits until a person approves it. Only a person
with an admin token can approve. You cannot, and trying other commands to get
the same effect defeats the review. Report it and wait. An approval expires
after 15 minutes by default, so say so.

**A protected environment takes a digest, not a tag.** Give
`--version sha256:<64 hex>`, taken from the image build. A tag is refused with
`protected environment requires a digest`. The manifest, the overlay and the
app's Compose file must also be committed: a deploy from a checkout with local
changes to them is refused.

**Do not reach for the flags that override a safety check.** `--allow-recreate`,
`--adopt`, `--replace-existing`, `--revert-schema` and `--volumes`, and the
commands `remove`, `destroy`, `prune`, `restore` and `key rotate`, replace or
delete data. Use one only when the person asked for exactly that in this
conversation, and show the dry run first. When a deploy is refused because it
would recreate a stateful app, tell the person. Do not add the flag.

**Do not redeploy to see if it works this time.** A failed deploy leaves
evidence. Read it, then decide. See "When a deploy fails" below.

**Know which token you hold.** After `berthy setup`, the CLI on this machine
uses the admin token that setup made. With it nothing is held for approval,
even on a protected environment, so the dry run and the person's yes are the
only review a change gets. For routine work after the first deploy, suggest an
agent token: the person runs
`berthy token create NAME -e ENV --agent --scope deploy` (or `--scope read`),
and from then on your changes on a protected environment wait for their
approval.

## Writing the manifest

Berthy reads `./berthy.yml`, else `./.berthy/berthy.yml`, plus
`berthy.<env>.yml` beside it. `--manifest-dir DIR` names another directory.

A small manifest with one image app and one Compose app:

```yaml
project: todo

registries:
  ghcr.io:
    username: acme
    password_secret: GHCR_TOKEN

apps:
  api:
    kind: image
    image: ghcr.io/acme/todo-api
    depends_on: [postgres]
    roles:
      web:
        replicas: 1
        port: 8080
        health:
          test: ["CMD", "curl", "-f", "http://localhost:8080/health"]
          interval: 15s
          timeout: 5s
          start_period: 30s
          retries: 3
    env:
      plain:
        DB_HOST: todo-db
        DB_PORT: "5432"
      secret:
        - POSTGRES_PASSWORD

  postgres:
    kind: compose
    file: deploy/postgres.yml
    stateful: true
    env:
      plain:
        POSTGRES_USER: todo
      secret:
        - POSTGRES_PASSWORD
```

This shows the shape only. Take every other key from `berthy docs`.

What trips people up:

- **Unknown keys, duplicate keys, YAML anchors and aliases are errors.** A typo
  is refused, not ignored.
- **Environment values are strings.** Write `DB_PORT: "5432"`. A bare `5432` is
  refused.
- **Durations are Go style**: `15s`, `2m`, `1h30m`. There is no `d`.
- **The manifest holds secret names, never values.** `env.secret` lists the
  names. `env.template` builds one value out of secrets, for example
  `DATABASE_URL: "postgres://todo:${POSTGRES_PASSWORD}@todo-db:5432/todo"`.
- **In an overlay, maps merge and lists replace.** An overlay list replaces the
  whole base list. `null` in an overlay removes the key for that environment.
  `null` is refused in `berthy.yml`.
- **A registry password is its own kind of secret.** The secret named by
  `registries.<host>.password_secret` is first set with
  `berthy secret set NAME --registry HOST -e ENV`. A secret listed under
  `env.secret` must not have `--registry`.
- **`protected: true` usually goes in the prod overlay.**
- **A new key needs `min_version`.** When the manifest uses a key that only a
  recent release knows, set `min_version` so an older CLI or agent says so
  plainly.

For a Compose app's file:

- Join the environment network yourself. Declare it as external with
  `name: ${BERTHY_NETWORK}` and give the service the alias other apps use.
  Berthy does not add it.
- Read manifest variables as `${NAME}`. Berthy writes them to the project's
  `.env` file.
- Do not publish a port on all interfaces, and do not use `build:`. Both are
  refused.
- Mark an app that holds data `stateful: true`, and never change its
  `project_name` once it holds data, because Compose names the volumes after
  it.

After every edit, run `berthy config validate -e ENV` for each environment and
fix what it reports. It lists every problem with file, line and path, and it
also warns about a valid manifest that is risky. It is not finished until it
prints `manifest valid`.

## Bringing Berthy to a project

1. Run `berthy version`. Read the project's Dockerfiles and Compose files to
   see what the apps are.
2. Write `berthy.yml` and the overlays. Validate each environment.
3. Set up the server. See "Setting up a server" below.
4. Settle the secrets. `berthy secret list -e ENV --manifest-dir .` prints a
   `missing:` line for each one a deploy needs. Generate the ones declared
   under `secrets` with `berthy secret generate -e ENV`. The person sets the
   rest.
5. Deploy. `berthy deploy -e ENV --version api=REF --dry-run` plans every app in
   `depends_on` order, and the same command without `--dry-run` runs it. A
   Compose app takes no `--version`. An image app needs one.
6. Check the result with `berthy wait APP --healthy -e ENV`, `berthy ps -e ENV`
   and `berthy doctor -e ENV`.
7. For CI, the person makes a deploy token with
   `berthy token create ci -e ENV --scope deploy --expires 90d` and stores it in
   the CI secret store. The job joins the private network, runs
   `berthy config validate`, then
   `berthy deploy APP -e ENV --version "$IMAGE_DIGEST" --commit "$(git rev-parse HEAD)"`.

## Setting up a server

`berthy setup` takes a bare Linux server to a running agent. It deploys
nothing. You can run it from start to finish.

The server needs systemd, a private address, and an account that is root or
has sudo without a password prompt. Setup uses the `ssh` on this machine with
the person's keys, and never takes a password. Run it from the repository root
so it reads the project, the network and `protected` from the manifest.

1. Preview it:
   `berthy setup -e ENV --host USER@SERVER --listen PRIVATE_ADDRESS:7710 --dry-run`.
   Nothing changes on the server. Each step that would act reports
   `would_change`. Add `--verbose` to see the commands behind each step.
2. Run the same command without `--dry-run`. If the person asked you to set
   the server up, the clean preview is your check and you go on. If setup was
   your idea, show them the preview and ask first, because it installs Docker
   when it is missing, turns on Swarm and adds a service.
3. Read the result. Exit `0` means every step is fine. Exit `1` names the step
   that failed. Fix the cause and run the same command again: every step
   checks first and acts only when something is missing, so a second run is
   safe. Run one setup at a time against a server.

`--listen` is needed on the first run only. A later run with a different
address is refused.

What a first run leaves behind, and what you do about each:

- **The admin token.** Setup saves it in this machine's credential store and
  prints nothing, and later commands find it there. Do not pass
  `--show-token`. When there is no store, or the save is not confirmed, setup
  prints the token once. That is the only copy. Give it to the person once,
  with the variable name setup names for it, and tell them to store it and set
  that variable. Do not write it to a file and do not repeat it. If it is
  lost, `berthy setup --new-token` adds another admin token.
- **A copy of the encryption key**, in `~/.berthy/keys`. Do not open it. Tell
  the person the path the `cli_key` step printed and that they should keep a
  second copy in a password manager. Without the key, the secrets of a lost
  server are gone.
- **A context in the CLI configuration**, written by the `cli_config` step. If
  that step reports `skipped`, do what its hint says.
- **Next steps.** Setup prints them. Without a terminal it skips its secrets
  guide, so continue with the secrets step above.

Things that stop a run:

- ssh refuses an unknown or changed host key. The person connects once with
  `ssh USER@SERVER` to check and accept it. Do not turn host key checking off.
- A development build on macOS or Windows has no release for the server to
  download. Pass `--binary PATH` with a Linux build for the server's
  architecture.
- The `verify` step runs the agent's `doctor`. A critical check that fails
  also fails the step, and the detail says which.

## When a deploy fails

1. `berthy history APP -e ENV` lists releases and failed deploys with their
   reasons and operation ids.
2. `berthy diagnostics OPERATION_ID -e ENV` prints the evidence of a failed
   operation. It needs a `deploy` token.
3. `berthy logs APP -e ENV --since 10m --tail 500` shows what the containers
   said. Add `--role NAME` or `--grep REGEX` to narrow it.
4. `berthy describe APP -e ENV` shows tasks, the last deploys and any drift
   from the applied release.

When an image deploy ends `rolled_back`, Berthy has put the previous release
back and checked it. A Compose deploy has no automatic rollback. Tell the person the
reason and the evidence, and propose the fix. To go back on purpose, use
`berthy rollback APP -e ENV --dry-run`, then without `--dry-run`.

A deploy refused because the lock is held names the holder and the reason.
Someone froze deploys on purpose. Report it and do not release the lock.

## MCP or CLI

If you have tools named `list_resources`, `describe_resource`,
`list_console_logs`, `list_deploys`, `get_deploy_diagnostics` and
`execute_resource_command`, the Berthy MCP server is connected. Prefer it for
looking at an environment and for `deploy`, `rollback`, `restart`,
`backup_run` and `restore`. Pass `dry_run` first. A result with
`"status": "held for approval"` is not an error: report the `approval_id` and
stop.

Everything else has no MCP tool on purpose. That covers secrets, `scale`,
`exec`, `run`, `prune`, `remove`, `destroy`, the lock, ingress, jobs and
approvals. Use the CLI for those, and expect most of them to be the person's
call.

To connect it, the person adds this to the client's `.mcp.json`:

```json
{
  "mcpServers": {
    "berthy": {
      "command": "berthy",
      "args": ["mcp", "-e", "prod", "--manifest-dir", "/path/to/repo"],
      "env": { "BERTHY_TODO_PROD_TOKEN": "${BERTHY_TODO_PROD_TOKEN}" }
    }
  }
}
```

The variable name is the one `berthy context list` shows for that environment.

## Commands

Scope is the least token that may run the command: `read`, then `deploy`, then
`admin`. Every command that talks to an agent also takes `-e ENV`, and most
take `--json`.

Read, with a `read` token:

- `ps [--all]`: apps, replicas, health, running images.
- `describe APP`: one app in full.
- `logs APP [--tail N] [--since 10m] [--grep REGEX] [--role NAME]`. Do not use
  `--follow`: it never returns.
- `history APP`, `stats`, `df`, `doctor`, `checks`, `jobs`, `audit`,
  `agent-info`, `lock status`, `backup list`, `ingress status`, `approvals`.
- `wait APP --healthy [--timeout 5m]`: blocks until healthy, at most 10m.

Change, with a `deploy` token:

- `deploy APP --version REF [--dry-run] [--diff] [--commit SHA]`
- `deploy --version APP=REF [--dry-run] [--diff]`: every app, in order.
- `rollback APP [--to RELEASE_ID] [--dry-run]`
- `restart APP [--role NAME] [--dry-run]`
- `scale APP --role NAME --replicas N [--dry-run]`
- `apply [--dry-run]`: environment settings such as probes and alerts, without
  deploying an app.
- `diagnostics OPERATION_ID`, `cancel OPERATION_ID`, `backup run NAME`,
  `job run NAME`, `job logs NAME`.

With an `admin` token, and usually the person's to run: `secret set`,
`secret generate`, `secret import`, `secret list`, `secret rm`, `exec`, `run`,
`restore`, `prune`, `remove`, `destroy`, `token create`, `token list`,
`token revoke`, `approve`, `reject`.

Local, with no agent: `setup`, `context add`, `context list`,
`context remove`, `config validate`, `config show`, `config schema`, `docs`,
`version`, `mcp`, `ui`.
