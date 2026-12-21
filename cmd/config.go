package cmd

import (
	"fmt"
	"os"

	"github.com/BurntSushi/toml"
	"github.com/spf13/cobra"
)

func newConfigCmd(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Print the resolved configuration",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, p, err := opts.resolve()
			if err != nil {
				return err
			}
			fmt.Printf("# project root: %s\n# config file:  %s\n", p.Root, p.ConfigFile)
			if _, err := os.Stat(p.localConfigFile()); err == nil {
				fmt.Printf("# local config: %s\n", p.localConfigFile())
			}
			return toml.NewEncoder(os.Stdout).Encode(cfg)
		},
	}
	opts.addBundleFlags(cmd)
	return cmd
}
