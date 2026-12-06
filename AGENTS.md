# mautrix-gvoice (the owner's fork)

Fork of the upstream Matrix-Google Voice bridge, carrying the owner's own changes: SMS Tapback reactions both ways in Google Messages' native format. Upstream docs: [README.md](README.md).

## Where things live

| Folder | What it holds |
|---|---|
| `pkg/` | bridge logic (`handlegvoice`, `handlematrix`, login) |
| `cmd/` | the program entry |
| `Dockerfile`, `build.sh` | image build; the live image is built locally and tagged `local/mautrix-gvoice:<change>-<commit>` |

## Route by task

| If | Do |
|---|---|
| changing the bridge | worktree branch, `go test ./...`, pull request into this fork's main; never open pull requests upstream without asking the owner |
| deploying | build the image, set its tag in ~/matrix/docker-compose.override.yml (`pull_policy: never`), recreate only `gvoice`, ask the owner first. Rollback: put the previous tag back. |
| the bridge is logged out | the `bridge-relogin` skill |

## The one rule

Take a database dump (nightly backup or a manual one in the Matrix backups folder) before any deploy, and check `docker compose exec gvoice /healthcheck.sh` after.
