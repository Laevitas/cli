//go:build !js

package cmd

import (
	"github.com/laevitas/cli/cmd/ask"
	"github.com/laevitas/cli/cmd/config"
	"github.com/laevitas/cli/cmd/dash"
	"github.com/laevitas/cli/cmd/update"
	"github.com/laevitas/cli/cmd/wallet"
	wscmd "github.com/laevitas/cli/cmd/ws"
)

func registerPlatformCommands() {
	rootCmd.AddCommand(ask.ChatCmd)
	rootCmd.AddCommand(config.Cmd)
	rootCmd.AddCommand(wallet.Cmd)
	rootCmd.AddCommand(update.Cmd)
	rootCmd.AddCommand(wscmd.Cmd)
	rootCmd.AddCommand(dash.Cmd)
	rootCmd.AddCommand(watchCmd)
}
