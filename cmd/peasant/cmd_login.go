package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/peasant-labs/peasant/internal/ask"
	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/peasant-labs/peasant/internal/claimprompt"
	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/store"
	"github.com/spf13/cobra"
)

// loginURLPrinter builds the onURL callback BuildLoginCommand hands to
// auth.LoginWith: it prints the exact login URL to out BEFORE the login blocks
// on the OAuth callback, on every run — not only when browser.Open fails — so a
// user whose browser opened to the wrong profile (or didn't open at all) can
// still find the link immediately. Kept as a standalone function so it is
// testable without driving the real network/browser login.
func loginURLPrinter(out io.Writer) func(string) {
	return func(loginURL string) {
		style := newCLIStyle(out)
		fmt.Fprintf(out, "log in to peasant online in your browser:\n\n%s\n\n", style.link(loginURL))
		fmt.Fprintf(out, "open it on this computer. it stops waiting after %s. %s stops it now.\n",
			auth.LoginWaitWords(), style.strong("ctrl+c"))
	}
}

func BuildLoginCommand() *cobra.Command {
	var local bool
	cmd := &cobra.Command{
		Use:   "login",
		Short: "Log in to peasant online via GitHub",
		Long: "Sign in to peasant online with your GitHub account.\n\n" +
			"The command prints a link, opens it in your browser and waits up to " + auth.LoginWaitWords() + "\n" +
			"while you sign in. Ctrl+C stops it. A script or a coding agent can start it; a\n" +
			"person then signs in in the browser.\n\n" +
			"If no browser opens, open the printed link yourself, in a browser on this same\n" +
			"computer. The sign-in answers to this computer only, so the link does not work\n" +
			"from another one, and there is no other way to sign in. On a machine without a\n" +
			"browser the command waits, then fails, and you stay logged out.\n\n" +
			"If you are already logged in, run peasant village logout first.",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfgPath := resolveConfigPath(cmd)
			configDir := configDirOverride(cmd)

			var villageURL string
			if local {
				villageURL = defaults.LocalVillageURL.String()
				// Auto-switch: clear any existing session so the user doesn't
				// have to manually logout before switching to local.
				_ = auth.LogoutFrom(cmd.Context(), configDir)
			} else {
				// Env var takes precedence over config file so that
				// PEASANT_VILLAGE_URL=https://localhost:8443 peasant login works as expected.
				villageURL = os.Getenv("PEASANT_VILLAGE_URL")
				if villageURL == "" {
					cfg, err := loadConfig(cfgPath)
					if err == nil && cfg.Village.URL != "" {
						villageURL = cfg.Village.URL
					}
				}
				if villageURL == "" {
					villageURL = defaults.DefaultVillageURL.String()
				}
			}

			ctx, stop := stoppable(cmd.Context())
			creds, err := auth.LoginWith(ctx, auth.LoginOptions{
				VillageURL: villageURL, ConfigHome: configDir, StateHome: stateDirOverride(cmd),
				OnURL: loginURLPrinter(cmd.OutOrStdout()),
			})
			stoppedBy := context.Cause(ctx)
			stop(nil)
			if errors.Is(err, context.Canceled) {
				holds := "nothing was changed"
				if local {
					holds = "you are logged out"
				}
				return stopped(cmd.OutOrStdout(), stoppedBy, holds)
			}
			if err != nil {
				// The reason stands apart from the address above it.
				fmt.Fprintln(cmd.OutOrStdout())
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s logged in as %s\n", newCLIStyle(cmd.OutOrStdout()).done("✓"), creds.Username)
			// The ownership question belongs to the standalone sign-in path. A
			// claim failure never fails a completed login: the decision is not
			// recorded, so `peasant user claim` can retry. The prompt key carries
			// the local owner id: a decision in one data directory never
			// suppresses the prompt in another that shares the state directory.
			claimDeps := signInClaimDeps{
				in:          cmd.InOrStdin(),
				out:         cmd.ErrOrStderr(),
				interactive: commandInputIsTerminal(cmd.InOrStdin()),
				statePath:   claimprompt.DefaultPath(defaults.ResolveStateDirPathWith(stateDirOverride(cmd)).String()),
				now:         func() int64 { return time.Now().UnixMilli() },
				capture: func(ctx context.Context) (auth.CredentialSnapshot, error) {
					return auth.CaptureCredentials(ctx, configDir)
				},
			}
			db, cleanup, dbErr := openDB(cmd)
			if dbErr != nil {
				fmt.Fprintln(cmd.ErrOrStderr(), claimPromptWarning(fmt.Errorf("open the local store: %w", dbErr)))
				return nil
			}
			defer cleanup()
			owner, ownerErr := db.LocalOwner(cmd.Context())
			if ownerErr != nil || owner == nil {
				message := "the local owner is missing"
				if ownerErr != nil {
					message = ownerErr.Error()
				}
				fmt.Fprintln(cmd.ErrOrStderr(), claimPromptWarning(fmt.Errorf("read the local owner: %s", message)))
				return nil
			}
			claimDeps.localOwnerID = owner.ID
			claimDeps.claim = func(ctx context.Context, snapshot auth.CredentialSnapshot, all bool) (store.ClaimResult, error) {
				return db.ClaimArtifacts(ctx, snapshot, all, store.ClaimSourceSignInPrompt, time.Now().UnixMilli())
			}
			if err := promptSignInClaim(cmd.Context(), creds, claimDeps); err != nil {
				if ask.Interrupted(err) {
					return err
				}
				fmt.Fprintln(cmd.ErrOrStderr(), claimPromptWarning(err))
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&local, "local", false, "Log in to a local development server of peasant online (https://localhost:8443)")
	_ = cmd.Flags().MarkHidden("local")
	return cmd
}
