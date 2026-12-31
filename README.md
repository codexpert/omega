<img src="docs/logo.svg" width="112" alt="Omega logo">

# Omega

Omega is a command center for your terminal. It puts servers, GitHub, DNS, CDN and email in one place, so you can see what needs attention and act on it without opening a dozen dashboards.

- **Servers:** CPU, memory, disk, network, failed services, live logs, SSH, commands on several servers at once, service and container restarts, reboots.
- **GitHub:** pull requests and issues across your organizations. Approve, merge, comment, close.
- **Services:** Cloudflare traffic, DNS, security events and certificates; Postmark and PostShiba sending, failures and message delivery; Bunny health.
- **Activity:** a log of every action you took from Omega.

Nothing is installed on your servers. Omega uses your own `ssh`, your `gh` login and API tokens kept in the system keychain.

![Overview: graphs of servers, traffic, email and GitHub, and what needs attention](docs/screenshots/overview.png)

*All screenshots use made-up data.*

## Contents

[Install](#install) · [First run](#first-run) · [Screens](#screens) · [Commands](#commands) · [Accounts](#accounts) · [Servers from any company](#servers-from-any-company) · [Server logins and overrides](#server-logins-and-overrides) · [Settings](#settings) · [Keys](#keys) · [Safety](#safety) · [Problems](#problems) · [Development](#development)

## Install

On macOS or Linux:

```sh
curl -fsSL https://raw.githubusercontent.com/codexpert/omega/main/install.sh | sh
```

This downloads one ready-made program, checks it, and puts it in `~/.local/bin`. You do not need Go or the source. If `omega` is not found afterwards, run the line the installer prints and open a new terminal. To install somewhere else, put `OMEGA_BIN=/some/folder` before `sh`.

You also need `ssh`, and for the GitHub tab the [GitHub CLI](https://cli.github.com), logged in with `gh auth login`. Omega is developed on macOS. On Linux, tokens are kept in the desktop's keyring; on a machine without one, use [environment variables](#several-accounts-with-one-provider).

### Update

```sh
omega update
```

This downloads the newest version and replaces the program. The old version stays if the new one does not start. `omega update --check` only looks. The app also checks when it starts and every hour, and shows a line in Overview when there is something new.

To remove Omega, delete `~/.local/bin/omega` and `~/.omega`. Run `omega auth remove <name>` for each account first, so its token leaves the keychain.

### From source

With Go 1.27 or newer:

```sh
git clone https://github.com/codexpert/omega.git
cd omega
go build -o bin/omega ./cmd/omega
```

To type `omega` from any folder, add an alias. For zsh, the macOS default, run this once from the project folder (for bash, use `~/.bashrc`):

```sh
echo "alias omega='$PWD/bin/omega'" >> ~/.zshrc
source ~/.zshrc
```

Here `omega update` gets the newest `main` from GitHub, lists what is new and rebuilds. If the folder has uncommitted changes or is on another branch, Omega leaves it alone and tells you why.

## First run

```sh
omega auth add hetzner acme-hetzner    # shows where to make the token, then asks for it
omega doctor                           # checks the config, ssh, GitHub and every account
omega                                  # opens the app
```

Set your GitHub organizations under `github: orgs:` in the config file (`omega config` prints its path).

## Screens

### Overview

The first screen (above) shows the last hour of average CPU, 24 hours of web traffic with failures in red, 7 days of email, and recently opened pull requests and issues. Below them is everything that needs attention; `Enter` opens it. A wide window also lists the servers closest to a limit, and a small one shows the numbers without graphs.

### Servers

![Server list](docs/screenshots/servers.png)

`Enter` opens a server, with its services, containers and processes:

![One server](docs/screenshots/server.png)

### GitHub

![Pull requests](docs/screenshots/github.png)

### Cloudflare

Every domain with its last 24 hours. `o` changes the sorting.

![Cloudflare domains](docs/screenshots/cloudflare.png)

`Enter` opens a domain. `Tab` moves between Traffic, DNS, Security and Settings, and `t` switches between 24 hours, 7 days and 30 days.

![Traffic of one domain](docs/screenshots/cloudflare-traffic.png)

DNS records that point to one of your servers name it. `s` opens that server.

![DNS records of one domain](docs/screenshots/cloudflare-dns.png)

### Postmark

Every mail server with its last 7 days. Sending domains are listed below them.

![Postmark servers](docs/screenshots/postmark.png)

`Enter` opens a server:

- **Sending:** daily chart, and why, from whom and to whom mail failed.
- **Messages:** the latest 500 per stream. `Enter` shows whether one was delivered, and the receiving server's reply. Message text is never shown.
- **Bounces:** each with its reason.
- **Suppressed:** addresses Postmark no longer sends to. `/` finds one. This list can be long, so it reloads only when you press `r`.
- **Settings:** tracking, streams and webhooks.

![Sending statistics of one server](docs/screenshots/postmark-sending.png)

### PostShiba

The team and each cluster open with the same kind of views: **Sending** (24 hours, 7 or 30 days, with why mail failed or was retried), **Messages**, **Failures** and **Settings**. The team also has **Suppressed**. `Enter` on a message shows its full history. PostShiba gives no subjects, so none are shown.

![Sending statistics of a PostShiba team](docs/screenshots/postshiba-sending.png)

![Latest messages of a PostShiba team](docs/screenshots/postshiba-messages.png)

When 20 or more items of one kind have a problem, such as customers' unverified domains, Overview shows them as one line. `Enter` lists them.

### Activity

![Actions taken from Omega](docs/screenshots/activity.png)

## Commands

| Command | What it does |
|---|---|
| `omega` | Opens the app |
| `omega auth add <type> <name>` | Checks an API token and saves it. Same name again replaces the token |
| `omega auth add <type> <name> --ssh-user <user>` | Same, and sets the SSH login for that account's servers |
| `omega auth list` | Lists accounts and whether their token is saved |
| `omega auth remove <name>` | Deletes the account and its token from this computer. Revoke the token at the provider too |
| `omega server add <name> <user@address>` | Adds one server of any company, after checking the login |
| `omega server remove <name>` | Forgets a server added this way. The server itself is not touched |
| `omega providers` | Lists the companies Omega can find servers at |
| `omega doctor` | Checks the config, `ssh`, GitHub and every account |
| `omega doctor --ssh` | Same, and logs in to every server |
| `omega servers` | Prints all servers |
| `omega servers --json` | Same, as JSON for scripts |
| `omega update` | Installs the newest version |
| `omega update --check` | Only says whether there is a new version |
| `omega config` | Prints the path of the config file |
| `omega version` | Prints the version |
| `omega help` | Prints this list |

Types: `hetzner`, `digitalocean`, `vultr`, `linode`, `hostinger`, `cloudflare`, `bunny`, `postmark`, `postshiba`, and any company you [add yourself](#servers-from-any-company).

## Accounts

`omega auth add` tells you where to create each token and which permissions to pick. Paste the token when asked; nothing shows while you paste. Restart Omega afterwards.

```sh
omega auth add hetzner      acme-hetzner
omega auth add digitalocean acme-do
omega auth add vultr        acme-vultr
omega auth add cloudflare   acme-cf
omega auth add bunny        acme-bunny
omega auth add postmark     acme-postmark
omega auth add postshiba    acme-postshiba
```

### Several accounts with one provider

Run `auth add` again with another name, as often as you like. Everything appears together in the app, and `/` filters by account name.

```sh
omega auth add cloudflare acme-cf
omega auth add cloudflare client-cf

omega auth add hetzner acme-production
omega auth add hetzner acme-staging
```

- Every name must be unique, even across providers. Use letters, digits, dots, dashes or underscores, up to 32 characters.
- **Hetzner:** a token covers one project, so add one account per project.
- **Cloudflare:** one token can cover several Cloudflare accounts. If it does, you need only one entry, and the OWNER column shows which account a domain belongs to.
- **Vultr, Linode, Hostinger:** power actions through the company are off until you add `--power`: `omega auth add vultr acme-vultr --power`. `--no-power` turns them off again.
- **Postmark:** use the *Account* API token, not a server token.
- **PostShiba:** use a Full access key, or a safer Support key entered as `TEAMID:KEY`, which shows team health only.

A token can also come from the environment, which wins over the keychain: `OMEGA_TOKEN_ACME_CF` for the account `acme-cf`. The account must still be in `accounts.yaml`.

## Servers from any company

Monitoring, logs, services, containers, commands and reboots only need SSH, so they work for a server of any company. Hosts in `~/.ssh/config` are listed by themselves. To add another server:

```sh
omega server add legacy-db root@203.0.113.20 --provider ovh
omega server add shop deploy@shop.example:2222 --key ~/.ssh/shop
```

Omega logs in once to check it, and saves nothing if that fails (`--no-check` skips this). `--provider` is only a label.

With an API token, Omega also finds new servers by itself, knows which ones are off, and can power them on. `omega providers` lists the companies this works for. To add one whose API uses a token, describe it in a small file; no Go needed: [docs/providers.md](docs/providers.md).

## Server logins and overrides

Omega finds servers through your accounts and `~/.ssh/config`, and logs in to the ones from a provider as `root`. If you connect another way, say so in `config.yaml`, then restart Omega.

**One server.** If you use `ssh ploi@203.0.113.10` for the server named `web-1`:

```yaml
overrides:
  web-1: {user: ploi}
```

Use the exact name from `omega servers`, including capitals. An override can set:

```yaml
overrides:
  web-1: {user: ploi}
  db-1: {user: deploy, port: 2222, key: ~/.ssh/deploy}
  api-1: {host: 10.0.0.5}             # connect to another address
  scratch: {hide: true}               # leave it out of Omega
  acme-staging/web-1: {user: ploi}    # two servers share a name: account/name
```

**All servers of one account:**

```sh
omega auth add hetzner acme-hetzner --ssh-user ploi
```

**All servers found through a provider:**

```yaml
ssh:
  user: ploi
```

The most specific setting wins: an override, then the account, then `ssh: user:`. If a provider's server is also in `~/.ssh/config`, that entry is used for the login.

**Servers from any other company**, if you prefer the file over `omega server add`:

```yaml
servers:
  - name: legacy-db
    host: 203.0.113.20
    user: root
    provider: ovh     # just a label
```

### SSH access

Your public key must be in `~/.ssh/authorized_keys` of the user Omega logs in as. If your key has a passphrase, load it first, because Omega cannot ask for it in the background:

```sh
ssh-add --apple-use-keychain ~/.ssh/id_rsa
```

Restarting services, rebooting over SSH and reading root-only logs need `root` or `sudo` without a password. Performance and other logs work without it.

## Settings

Everything is in `~/.omega`, or in `$OMEGA_HOME` if you set it:

| File | What |
|---|---|
| `config.yaml` | Your settings, with comments. Omega never edits it |
| `accounts.yaml` | Account names, written by `omega auth`. No tokens |
| `servers.yaml` | Servers added with `omega server add` |
| `providers/` | Your own [provider files](docs/providers.md) |
| `audit.jsonl` | Every action taken from Omega, including the text of commands you run |
| `cache/` | Last known data, for a fast start |

The main settings in `config.yaml`:

```yaml
github:
  orgs: [acme, acme-labs]

ssh:
  user: root            # default login for servers found through a provider
  import_config: true   # also list hosts from ~/.ssh/config
  ignore: [orb]         # ~/.ssh/config hosts to skip

refresh:
  servers: 2m           # at least 30s
  metrics: 15s          # at least 5s
  github: 5m            # at least 30s

logs:                   # extra files for the log picker
  - /home/*/*/storage/logs/*.log

read_only: false        # true turns off every action; SSH logins still work
```

## Keys

`?` shows these in the app.

| Where | Keys |
|---|---|
| Everywhere | `1`-`5` or `Tab` switch tab, `/` filter, `r` refresh, `Esc` back, `q` back or quit |
| Servers | `Enter` open, `s` SSH, `l` logs, `p` power, `!` run a command, `Space` mark several for `!`, `o` sort, `y` copy IP, `w` provider console |
| One server | `Tab` switch list, `Enter` actions, `l` logs for the row, `L` choose any log |
| Logs | `/` filter, `e` errors and warnings only, `Space` pause, `w` wrap |
| GitHub | `p` pull requests, `i` issues, `m` only mine, `Enter` open, `o` browser, `a` actions |
| Services | `Left`/`Right` provider, `o` sort, `Enter` open, `a` actions, `w` dashboard |
| One domain or mail server | `Tab` switch view, `t` time range, `Enter` details, `y` copy, `s` go to the server a DNS record points at |

## Safety

- Reboot, shut down, power off and reset ask you to type the server's name. Merging asks for the pull request number. Other actions ask for a yes.
- Every action is logged in `audit.jsonl`. Do not type secrets into `!` commands, because their text is logged.
- After a refused login Omega stops trying, so it cannot get your address banned. `s`, or `r` on the server's page, tries again.
- A server's host key is never accepted in the background. Press `s` to log in once and check it.
- Port forwards in `~/.ssh/config` are not opened.

Start with read-only tokens, and add write permission only for the actions you want.

## Problems

| You see | Do this |
|---|---|
| Login refused | Check the user with `ssh user@host`, then set an [override](#server-logins-and-overrides) |
| Host key not accepted | Press `s` on the server and accept it once |
| `token needs permission ...` | Add that permission at the provider. If that creates a new token, run `omega auth add` again with the same name |
| A new account or setting is missing | Restart Omega |
| Anything else | `omega doctor --ssh` |

## Development

```sh
go test ./...
OMEGA_DOCKER=1 go test ./internal/tui ./internal/inspect ./test/vps   # throwaway servers
OMEGA_LIVE=1 go test ./internal/tui ./internal/github                 # reads GitHub, changes nothing
OMEGA_LIVE_CLOUDFLARE=<account> go test ./internal/tui                # reads a saved Cloudflare account
OMEGA_LIVE_POSTMARK=<account> go test ./internal/tui                  # reads a saved Postmark account
OMEGA_LIVE_POSTSHIBA=<account> go test ./internal/tui                 # reads a saved PostShiba account
./docs/screenshots.sh                                                 # redraws the screenshots (macOS)
```

Reading from Hetzner, Cloudflare, Postmark, PostShiba and GitHub is tested with real accounts; actions on them are tested against simulated replies. DigitalOcean, Bunny, Vultr, Linode and Hostinger are tested only against simulated replies so far.

**Releases.** Every push to `main` that changes more than documentation is tested and published as a release by `.github/workflows/release.yml`. `scripts/build.sh <version> <folder>` builds the same files locally.

**Adding a provider.** Servers: write a [provider file](docs/providers.md) and put it in `internal/infra/restapi/providers`, with an example reply in the test. If its API needs more than that, implement `infra.Provider`. Anything else: implement `services.Service`, and `services.Paneler` for a page with several views (see `internal/services/cloudflare/panes.go`). Then add it to `internal/app/app.go`, `config.AccountTypes` and the guide in `internal/cli/auth.go`.

## License

[MIT](LICENSE)
