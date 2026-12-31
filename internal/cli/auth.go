package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/codexpert/omega/internal/config"
	"github.com/codexpert/omega/internal/infra/restapi"
)

// guides says where each provider's token is made and what to allow it.
var guides = map[string]string{
	"hetzner": `Hetzner Console (https://console.hetzner.com): open the project, then
Security > API tokens > Generate API token.
Permission: "Read" to view only; "Read & Write" to also use power actions.
A token covers one project, so add one account per project.`,

	"digitalocean": `DigitalOcean (https://cloud.digitalocean.com/account/api/tokens):
API > Tokens > Generate New Token, then choose "Custom Scopes".
To view: droplet:read and actions:read.
For power actions also: droplet:update.`,

	"cloudflare": `Cloudflare (https://dash.cloudflare.com/?to=/:account/settings/profile/api-tokens):
profile icon > Settings > API tokens > Create token (custom token).
To view: Zone > Zone > Read, Zone > DNS > Read, Zone > Zone Settings > Read
and Zone > Analytics > Read.
To see certificates also: Zone > SSL and Certificates > Read.
For actions also: Zone > Cache Purge > Purge (purge the cache) and
Zone > Zone Settings > Edit (development mode).
Limit the token to the zones you want to see.`,

	"bunny": `bunny.net (https://dash.bunny.net/account/scoped-api-keys): Create API Key.
To view, on all resources: PullZone.Read, PullZone.Statistics, DnsZone.Read
and StorageZone.Read.
To purge the cache also: PullZone.Purge.
If the check is refused, use the account API key instead (Account > API Key);
it has full access to the account.`,

	"postmark": `Postmark (https://account.postmarkapp.com): API Tokens tab of the account
(not of a single server). Copy the Account API token.
Only the account owner and account admins can see it. Postmark has no
read-only version of this token.`,

	"postshiba": `PostShiba (https://app.postshiba.com): API keys in the sidebar > Create API key.
Access: "Full access" ("Send only" cannot list anything). The access level
cannot be changed later. Creating a key needs the Team Administrator role.
A Full access key can also send mail and change the account. The safer
"Support" access shows team health only; enter it as TEAMID:KEY, with the team
id from the API keys page.`,
}

var (
	// The same rule config applies, checked before anything is saved.
	accountName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	sshUser     = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*\$?$`)
)

// Longer names are refused: they are probably a token typed in the wrong place,
// and names are written to the config file and printed.
const maxName = 32

const notAsArgument = "tokens are not accepted on the command line, where shell history and the process list expose them; " +
	"run the command without it and paste at the prompt, or pipe it in (if that was a real token, replace it)"

func (d *Deps) auth(args []string) error {
	switch {
	case len(args) > 0 && args[0] == "add":
		return d.authAdd(args[1:])
	case len(args) == 1 && args[0] == "list":
		return d.authList()
	case len(args) == 2 && args[0] == "remove":
		return d.authRemove(args[1])
	}
	return fmt.Errorf("use auth add, auth list or auth remove <name>; %w", errUsage)
}

// parseAdd also returns --power or --no-power, if one was given.
func parseAdd(args []string) (config.Account, string, error) {
	var a config.Account
	var pos []string
	power := ""
	for i := 0; i < len(args); i++ {
		flag, value, inline := strings.Cut(args[i], "=")
		switch {
		case flag == "--ssh-user":
			if !inline && i+1 < len(args) {
				i++
				value = args[i]
			}
			if !sshUser.MatchString(value) {
				return a, "", fmt.Errorf("--ssh-user needs a login name; %w", errUsage)
			}
			a.SSHUser = value
		case args[i] == "--power" || args[i] == "--no-power":
			power = args[i]
		case strings.HasPrefix(args[i], "-"):
			return a, "", fmt.Errorf("unknown option; %s; %w", notAsArgument, errUsage)
		default:
			pos = append(pos, args[i])
		}
	}
	if len(pos) > 2 {
		return a, "", fmt.Errorf("%s; %w", notAsArgument, errUsage)
	}
	if len(pos) < 2 {
		return a, "", fmt.Errorf("use auth add <type> <name> (types: %s); %w", strings.Join(config.Types(), ", "), errUsage)
	}
	a.Type, a.Name = pos[0], pos[1]
	if !slices.Contains(config.Types(), a.Type) {
		return a, "", fmt.Errorf("unknown account type (supported: %s). For another company see: omega providers; %w", strings.Join(config.Types(), ", "), errUsage)
	}
	if power != "" && slices.Contains(config.AccountTypes, a.Type) {
		return a, "", fmt.Errorf("%s is only for companies that come from a provider file; here the token's own permissions decide; %w", power, errUsage)
	}
	if len(a.Name) > maxName {
		return a, "", fmt.Errorf("account name is over %d characters; if that was a token, %s; %w", maxName, notAsArgument, errUsage)
	}
	if !accountName.MatchString(a.Name) {
		return a, "", fmt.Errorf("account name: use letters, digits, dot, dash or underscore; %w", errUsage)
	}
	return a, power, nil
}

func (d *Deps) authAdd(args []string) error {
	a, power, err := parseAdd(args)
	if err != nil {
		return err
	}
	// A broken config should be reported before the user goes to make a token.
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	guide, canPower := guides[a.Type], false
	if !slices.Contains(config.AccountTypes, a.Type) {
		f, err := restapi.Load(config.ProvidersDir(), a.Type)
		if err != nil {
			return err
		}
		guide, canPower = f.Help, len(f.Power) > 0
		if power == "--power" && !canPower {
			return fmt.Errorf("the provider file of %s has no power actions", a.Type)
		}
	}
	var old *config.Account
	if i := slices.IndexFunc(cfg.Accounts, func(c config.Account) bool { return c.Name == a.Name }); i >= 0 {
		old = &cfg.Accounts[i]
		if old.Type != a.Type {
			return fmt.Errorf("account %q already exists with type %s; pick another name", a.Name, old.Type)
		}
		if a.SSHUser == "" {
			a.SSHUser = old.SSHUser
		}
		a.Power = old.Power
	}
	if power != "" {
		a.Power = power == "--power"
	}

	if guide != "" {
		for l := range strings.Lines(guide) {
			fmt.Fprintln(d.Stdout, strings.TrimRight(clean(l), " "))
		}
		fmt.Fprintln(d.Stdout)
	}
	token, err := d.readToken()
	if err != nil {
		return err
	}

	ctx, cancel := timeout(30 * time.Second)
	defer cancel()
	summary, err := d.Verify(ctx, a, token)
	summary, err = redact(summary, err, token)
	if err != nil {
		return fmt.Errorf("token check failed, nothing saved: %w", err)
	}

	if err := d.SetToken(a, token); err != nil {
		_, err = redact("", err, token)
		return fmt.Errorf("could not save the token to the keychain: %w", err)
	}
	if err := config.SaveAccount(a); err != nil {
		if old == nil {
			err = errors.Join(err, d.DeleteToken(a))
		}
		return fmt.Errorf("could not update the account list: %w", err)
	}
	fmt.Fprintf(d.Stdout, "Added %s account %q: %s\n", a.Type, a.Name, clean(summary))
	switch {
	case a.Power:
		fmt.Fprintln(d.Stdout, "Power actions are on for this account. To turn them off, repeat the command with --no-power")
	case canPower:
		fmt.Fprintln(d.Stdout, "Power actions through the provider are off. To allow them, repeat the command with --power")
	}
	return nil
}

func (d *Deps) readToken() (string, error) {
	var token string
	var err error
	if d.ReadPassword != nil {
		fmt.Fprint(d.Stdout, "Token (hidden): ")
		token, err = d.ReadPassword()
		fmt.Fprintln(d.Stdout)
	} else {
		token, err = bufio.NewReader(io.LimitReader(d.Stdin, 4096)).ReadString('\n')
		if errors.Is(err, io.EOF) {
			err = nil
		}
	}
	if err != nil {
		return "", errors.New("could not read the token, nothing saved")
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return "", errors.New("no token entered, nothing saved")
	}
	if strings.ContainsFunc(token, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return "", errors.New("the token contains spaces or control characters; copy it again, nothing saved")
	}
	return token, nil
}

func (d *Deps) authList() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if len(cfg.Accounts) == 0 {
		fmt.Fprintln(d.Stdout, "No accounts yet. Add one: omega auth add <type> <name>")
		return nil
	}
	w := tabwriter.NewWriter(d.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tTYPE\tTOKEN")
	for _, a := range cfg.Accounts {
		state := "saved"
		if _, err := d.Token(a); err != nil {
			state = "missing: " + clean(err.Error())
		}
		fmt.Fprintf(w, "%s\t%s\t%s\n", a.Name, a.Type, state)
	}
	return w.Flush()
}

func (d *Deps) authRemove(name string) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(cfg.Accounts, func(a config.Account) bool { return a.Name == name })
	if i < 0 {
		return errors.New("no account with that name; see: omega auth list")
	}
	// Token first: if this fails the account stays listed and can be retried.
	if err := d.DeleteToken(cfg.Accounts[i]); err != nil {
		return fmt.Errorf("could not delete the token from the keychain: %w", err)
	}
	if err := config.RemoveAccount(name); err != nil {
		return fmt.Errorf("token deleted, but could not update the account list: %w", err)
	}
	fmt.Fprintf(d.Stdout, "Removed %q. The token is still valid at the provider until you revoke it there.\n", name)
	return nil
}
