package cmd

import (
	"fmt"

	"github.com/spf13/cobra"
)

var version = "0.2.1"

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the rly version",
		Args:  cobra.NoArgs,
		Run:   func(cmd *cobra.Command, _ []string) { fmt.Println("rly", version) },
	}
}
