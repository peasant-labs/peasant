package main

import (
	"errors"
	"fmt"

	"github.com/peasant-labs/peasant/internal/auth"
	"github.com/spf13/cobra"
)

func BuildLogoutCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "Log out from peasant online",
		RunE: func(cmd *cobra.Command, args []string) error {
			err := auth.LogoutFrom(cmd.Context(), configDirOverride(cmd))
			if errors.Is(err, auth.ErrSignedOut) {
				fmt.Fprintln(cmd.OutOrStdout(), "you are already logged out.")
				return nil
			}
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "Logged out successfully")
			return nil
		},
	}
}
