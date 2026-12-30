# Omega

One terminal app for servers, GitHub, DNS/CDN and email. Built with Go and Bubble Tea.

## Start

```sh
go build -o bin/omega ./cmd/omega
./bin/omega                              # the app
./bin/omega auth add hetzner <name>      # one per Hetzner project
./bin/omega auth add digitalocean <name>
./bin/omega auth add cloudflare <name>   # also: bunny, postmark, postshiba
./bin/omega doctor                       # check the setup (--ssh also tries every server)
```

`auth add` says which permissions to pick, checks the token, and saves it in the macOS Keychain. GitHub uses your `gh` login. Press `?` in the app for all keys.

## Files

Everything is in `~/.omega` (or `$OMEGA_HOME`):

| File | What |
|---|---|
| `config.yaml` | Your settings, with comments. Omega never edits it |
| `accounts.yaml` | Account names, written by `omega auth`. No tokens |
| `audit.jsonl` | Every action taken from Omega, including the text of commands you run |
| `cache/` | Last known data, for a fast start |

## Servers

They come from the Hetzner and DigitalOcean APIs, `~/.ssh/config`, and `servers:` in the config. Nothing is installed on them: Omega uses your own `ssh`, keys and known hosts.

- A host key you have not accepted is never accepted in the background. Press `s` to log in once.
- After a refused login Omega stops trying, so it cannot get your address banned. `s`, or `r` on the server's page, tries again.
- Service, reboot and root-only log features need root or passwordless `sudo`.
- Port forwards in `~/.ssh/config` are not opened by Omega.

`read_only: true` in the config turns off every action. SSH logins still work.

## Tests

```sh
go test ./...
OMEGA_DOCKER=1 go test ./internal/tui ./internal/inspect ./test/vps   # throwaway servers
OMEGA_LIVE=1 go test ./internal/tui ./internal/github                 # reads GitHub, changes nothing
OMEGA_LIVE_CLOUDFLARE=<account> go test ./internal/tui                # reads a saved Cloudflare account
```

## Adding a provider

Servers: implement `infra.Provider`. Anything else: implement `services.Service`, and `services.Paneler` for a page with several views (see `services/cloudflare/panes.go`). Then add it to `internal/app/app.go`, `config.AccountTypes` and the guide in `internal/cli/auth.go`.
