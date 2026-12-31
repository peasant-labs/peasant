## peasant village login

Log in to peasant online via GitHub

### Synopsis

Sign in to peasant online with your GitHub account.

The command prints a link, opens it in your browser and waits up to 5 minutes
while you sign in. Ctrl+C stops it. A script or a coding agent can start it; a
person then signs in in the browser.

If no browser opens, open the printed link yourself, in a browser on this same
computer. The sign-in answers to this computer only, so the link does not work
from another one, and there is no other way to sign in. On a machine without a
browser the command waits, then fails, and you stay logged out.

If you are already logged in, run peasant village logout first.

```
peasant village login [flags]
```

### Options

```
  -h, --help   help for login
```

### Options inherited from parent commands

```
      --config string       Path to config file (default "~/.config/peasant/config.yaml")
      --config-dir string   Override the config directory (default: $XDG_CONFIG_HOME or ~/.config); config lives under <config-dir>/peasant
      --data-dir string     Override the data directory (default: $XDG_DATA_HOME or ~/.local/share); the DB + peasant-sync live under <data-dir>/peasant
      --state-dir string    Override the state directory (default: $XDG_STATE_HOME or ~/.local/state); logs/PID live under <state-dir>/peasant
  -v, --version             Print the version
```

### SEE ALSO

* [peasant village](peasant_village.md)	 - Interact with peasant online

