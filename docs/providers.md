# Provider files

A provider file tells Omega how a company's API lists servers. With one, `omega auth add <type> <name>` works for that company, and its servers appear like all others.

It works for APIs that take a fixed token and answer in JSON. AWS, Google Cloud, Azure and OVH sign each request in their own way, so a file cannot describe them. Add those servers with `omega server add`.

## Make one

1. Print an example and save it under the company's name, in small letters. The name becomes the account type:

   ```sh
   mkdir -p ~/.omega/providers
   omega providers show linode > ~/.omega/providers/acme.yaml
   ```

2. Change it to match the company's API documentation.
3. Check that it can be read, then add your token:

   ```sh
   omega providers
   omega auth add acme my-account
   omega servers
   ```

If a field is wrong, the message lists what the reply holds instead. `auth add` also counts servers without a public address or with an unknown status, which usually means that `ip` or `status` needs a fix.

A file with the name of one of Omega's own, such as `vultr.yaml`, replaces it.

## Example

```yaml
title: Acme Cloud
help: |
  Acme (https://acme.example/tokens): create a token that can read servers.
api: https://api.acme.example

list:
  path: /v1/servers?per_page=100
  items: servers
  next: meta.next

fields:
  id: id
  name: [label, hostname]
  ip: networks.address
  region: region
  status: state

status:
  running: [active]
  stopped: ["off"]
  busy: [starting, stopping]

power:
  power on: POST /v1/servers/{id}/start
  shut down: {call: "POST /v1/servers/{id}/action", body: {type: shutdown}}
```

## Keys

| Key | What |
|---|---|
| `title` | The company's name, for messages |
| `help` | Shown by `omega auth add`: where to make a token and what to allow it |
| `api` | Address of the API. It must be `https`, because the token goes along with every request |
| `headers` | How the token is sent. Without it: `Authorization: Bearer {token}`. For a user name and password, use `Authorization: Basic {token_base64}` and enter `user:password` as the token |
| `list.path` | The request that lists servers |
| `list.items` | Where the reply holds the servers. Leave it out if the reply itself is the list |
| `list.next` | Where the reply holds the next page: a link, or a value to send as `list.next_param` |
| `list.page_param` | For numbered pages: the name of the page parameter. `list.pages` is where the reply holds the number of pages; without it, Omega reads on until a page is empty |
| `fields` | Which field means what. Needed: `id` and `ip`. Also: `name`, `private_ip`, `region`, `size`, `cpus`, `memory_mb` or `memory_gb`, `disk_gb` or `disk_mb`, `image`, `tags`, `created`, `status` |
| `status` | The company's words for `running`, `stopped` and `busy`. Any other word shows as unknown |
| `console` | Web page of a server, with `{id}`, for the `w` key |
| `power` | Requests for `power on`, `reboot`, `shut down`, `power off` and `hard reset`. Leave out what the company does not offer |

Dots go deeper: `specs.memory`. Lists on the way are searched, so `networks.address` works for `[{"address": "203.0.113.5"}]`. With several paths, the first that holds something is used. Of several addresses, `ip` takes the first public one.

## Power actions

They stay off until you allow them for an account:

```sh
omega auth add acme my-account --power
```

Check in the company's documentation what each request does. `reboot` and `shut down` must be clean ones, through the operating system. If the documentation says "hard", or does not say, use `hard reset` and `power off`: Omega then warns that unsaved data can be lost. Without a `reboot` in the file, Omega offers one over SSH.

Omega still asks you to type the server's name first. It sends each request once and then watches the server's status.
